package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"auto-dba/internal/instoverview"
	"auto-dba/internal/promclient"
	"auto-dba/internal/store"
)

type hostSnapshot struct {
	disk              instoverview.HostDisk
	mounts            []instoverview.HostMount
	at, err, instance string
	stale             bool
}

func hostCacheKey(r overviewRow) string {
	return strings.Join([]string{r.ID, r.EnvID, r.IDC, r.Host, r.Domain, r.Name}, "\x00")
}

// Index before applying search and environment filters. A shared alias must
// not become unique merely because another host is off screen.
type hostOwners map[string]string

func indexHosts(list []store.Instance) hostOwners {
	o := hostOwners{}
	for _, i := range list {
		if !store.IsHostInstanceType(i.DBType) {
			continue
		}
		for _, alias := range hostAliases(i.Host, i.Name, instoverview.HostDisplayDomain(i.Tags, i.Domains, i.DomainName)) {
			for _, dc := range []string{"", strings.ToLower(strings.TrimSpace(i.IDC))} {
				k := dc + "\x00" + alias
				if id, ok := o[k]; ok && id != i.ID {
					o[k] = ""
				} else {
					o[k] = i.ID
				}
			}
		}
	}
	return o
}
func hostAliases(host, name, domain string) []string {
	return instoverview.HostAddrs(append([]string{host, name}, strings.Split(strings.ReplaceAll(domain, "，", ","), ",")...))
}

type exporter struct{ instance, idc, job, ip string }

func sourceOf(m map[string]string) exporter {
	return exporter{m["instance"], strings.ToLower(m["idc"]), m["job"], m["ip"]}
}

// Never select the first result from a shared domain or an ambiguous IP.
func pickExporter(r overviewRow, sources map[exporter][]promclient.Sample) (exporter, string) {
	var best exporter
	score := 0
	ambiguous := false
	for src, samples := range sources {
		if src.instance == "" || (src.idc != "" && r.IDC != "" && !strings.EqualFold(src.idc, r.IDC)) {
			continue
		}
		dc := ""
		if r.IDC != "" {
			dc = src.idc
		}
		address := store.HostAddrKey(src.instance)
		if src.ip != "" && net.ParseIP(store.HostAddrKey(src.ip)) != nil {
			if net.ParseIP(address) == nil {
				address = store.HostAddrKey(src.ip)
			}
		}
		if owner, exists := r.owners[dc+"\x00"+address]; exists && owner != r.ID {
			if address == store.HostAddrKey(r.Host) {
				ambiguous = true
			}
			continue
		}
		rank := 0
		for _, s := range samples {
			for _, label := range []string{"instance", "ip", "domain", "nodename", "hostname"} {
				key := store.HostAddrKey(s.Metric[label])
				if key == "" {
					continue
				}
				id, ok := r.owners[dc+"\x00"+key]
				if !ok {
					continue
				}
				if id == "" {
					for _, a := range hostAliases(r.Host, r.Name, r.Domain) {
						if key == a {
							ambiguous = true
						}
					}
					continue
				}
				if id != r.ID {
					continue
				}
				weight := 1
				if key == store.HostAddrKey(r.Host) {
					weight = 3
					if label == "instance" {
						weight = 4
					}
				}
				if dc != "" {
					weight += 1
				}
				rank = max(rank, weight)
			}
		}
		if rank > score {
			score = rank
			best = src
		} else if rank > 0 && rank == score {
			best = exporter{}
		}
	}
	if best.instance != "" {
		return best, ""
	}
	if score > 0 || ambiguous {
		return best, "监控匹配不唯一"
	}
	return best, "未匹配监控"
}

const fsSelector = `{__name__=~"node_filesystem_(size|avail)_bytes",fstype=~"ext[234]|xfs|btrfs|zfs|f2fs|bcachefs"`

func diskQuery(aliases []string, discovery bool) string {
	parts := []string{}
	for _, a := range aliases {
		if a != "" {
			parts = append(parts, regexp.QuoteMeta(a))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	pattern := "(" + strings.Join(parts, "|") + ")(:[0-9]+)?"
	clauses := []string{fmt.Sprintf(fsSelector+",instance=~%q}", pattern)}
	if discovery {
		for _, label := range []string{"domain", "ip", "hostname"} {
			clauses = append(clauses, fmt.Sprintf(fsSelector+",%s=~%q}", label, pattern))
		}
		clauses = append(clauses, fmt.Sprintf("node_uname_info{nodename=~%q}", pattern))
	}
	return strings.Join(clauses, " or ")
}

func parseMounts(samples []promclient.Sample, now time.Time) hostSnapshot {
	type pair struct {
		m           instoverview.HostMount
		size, avail bool
	}
	pairs := map[string]*pair{}
	for _, s := range samples {
		metric := s.Metric["__name__"]
		if metric == "node_uname_info" {
			continue
		}
		path := s.Metric["mountpoint"]
		if path == "/boot" || path == "/boot/efi" {
			continue
		}
		labels := map[string]string{}
		for k, v := range s.Metric {
			if k != "__name__" {
				labels[k] = v
			}
		}
		b, _ := json.Marshal(labels)
		p := pairs[string(b)]
		if p == nil {
			p = &pair{m: instoverview.HostMount{Path: path, Device: s.Metric["device"]}}
			pairs[string(b)] = p
		}
		v, ok := promclient.InstantValue(s)
		if !ok || math.IsNaN(v) || math.IsInf(v, 0) {
			continue
		}
		if metric == "node_filesystem_size_bytes" {
			p.m.Size = v
			p.size = true
		}
		if metric == "node_filesystem_avail_bytes" {
			p.m.Avail = v
			p.avail = true
		}
	}
	var mounts []instoverview.HostMount
	var badRoot, badData bool
	for _, p := range pairs {
		if !p.size || !p.avail || p.m.Size <= 0 || p.m.Avail < 0 || p.m.Avail > p.m.Size || p.m.Path == "" || p.m.Device == "" {
			if p.m.Path == "/" {
				badRoot = true
			} else {
				badData = true
			}
			continue
		}
		mounts = append(mounts, p.m)
	}
	sort.Slice(mounts, func(i, j int) bool { return mounts[i].Path < mounts[j].Path })
	snap := hostSnapshot{}
	if len(mounts) == 0 || mounts[0].Path != "/" {
		snap.err = "缺少根分区指标"
	}
	if badRoot || badData {
		snap.err = "文件系统指标不完整"
	}
	seen := map[string]bool{}
	for _, m := range mounts {
		if seen[m.Device] || (badData && m.Path != "/") || (badRoot && m.Path == "/") {
			continue
		}
		seen[m.Device] = true
		target := &snap.disk.Data
		if m.Path == "/" {
			if snap.disk.System.Size > 0 {
				return hostSnapshot{err: "根分区匹配不唯一"}
			}
			target = &snap.disk.System
		}
		target.Size += m.Size
		target.Used += m.Size - m.Avail
		snap.mounts = append(snap.mounts, m)
		snap.at = now.Format(time.RFC3339)
	}
	return snap
}

func fetchDisks(cli *promclient.Client, expr string, now time.Time) ([]promclient.Sample, string) {
	if expr == "" {
		return nil, "缺少主机地址"
	}
	if cli == nil {
		return nil, "未配置 Prometheus"
	}
	for attempt := 0; ; attempt++ {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		samples, err := cli.Query(ctx, expr, now)
		cancel()
		if err == nil {
			return samples, ""
		}
		var ne net.Error
		var he *promclient.HTTPError
		if errors.As(err, &he) {
			code := he.StatusCode
			if attempt == 0 && (code >= 500 || code == 429) {
				continue
			}
			switch code {
			case 401, 403:
				return nil, fmt.Sprintf("监控认证或权限异常（%d）", code)
			case 502, 503, 504:
				return nil, fmt.Sprintf("监控网关异常（%d）", code)
			default:
				return nil, fmt.Sprintf("监控查询失败（%d）", code)
			}
		}
		if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &ne) {
			if attempt == 0 {
				continue
			}
			if ne == nil || ne.Timeout() {
				return nil, "监控查询超时"
			}
			return nil, "监控连接失败"
		}
		return nil, "监控查询失败，请检查连接和权限"
	}
}

func collectDiskBatch(cli *promclient.Client, rows []overviewRow, now time.Time) []hostSnapshot {
	var aliases []string
	for _, r := range rows {
		aliases = append(aliases, hostAliases(r.Host, r.Name, r.Domain)...)
		// Cached targets narrow discovery to one round trip. Labels must still match.
		if r.cachedExporter != "" {
			aliases = append(aliases, r.cachedExporter)
		}
	}
	samples, problem := fetchDisks(cli, diskQuery(instoverview.HostAddrs(aliases), true), now)
	sources := map[exporter][]promclient.Sample{}
	for _, s := range samples {
		k := sourceOf(s.Metric)
		sources[k] = append(sources[k], s)
	}
	results := make([]hostSnapshot, len(rows))
	selected := make([]exporter, len(rows))
	var missing []string
	for i, r := range rows {
		if problem != "" {
			results[i].err = problem
			continue
		}
		src, reason := pickExporter(r, sources)
		selected[i] = src
		results[i].err = reason
		if reason != "" {
			continue
		}
		fs := false
		for _, s := range sources[src] {
			if s.Metric["__name__"] != "node_uname_info" {
				fs = true
				break
			}
		}
		if !fs {
			missing = append(missing, src.instance)
		}
	}
	if len(missing) > 0 {
		extra, err := fetchDisks(cli, diskQuery(missing, false), now)
		for _, s := range extra {
			k := sourceOf(s.Metric)
			sources[k] = append(sources[k], s)
		}
		if err != "" {
			for i, src := range selected {
				for _, m := range missing {
					if src.instance == m {
						results[i].err = err
					}
				}
			}
		}
	}
	for i, src := range selected {
		if results[i].err != "" {
			continue
		}
		snap := parseMounts(sources[src], now)
		if h := rows[i].HostInfo; h != nil && h.DataDiskGB > 0 && snap.disk.Data.Size == 0 && snap.err == "" {
			snap.err = "未采集到数据盘挂载"
		}
		snap.instance = src.instance
		results[i] = snap
	}
	return results
}

func (h *OverviewHandler) collectHostDisk(tid string, rows []overviewRow) {
	cli, _ := h.promClientWithTimeout(10 * time.Second)
	h.attachHostInfo(tid, rows)
	h.sampleHostBatches(tid, rows, cli)
}

func (h *OverviewHandler) sampleHostBatches(tid string, rows []overviewRow, cli *promclient.Client) {
	sem := make(chan struct{}, 3)
	var wg sync.WaitGroup
	for start := 0; start < len(rows); start += 30 {
		batch := rows[start:min(start+30, len(rows))]
		sem <- struct{}{}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			results := collectDiskBatch(cli, batch, time.Now())
			h.mu.Lock()
			defer h.mu.Unlock()
			if h.hostDisk == nil {
				h.hostDisk = map[string]map[string]hostSnapshot{}
			}
			if h.hostDisk[tid] == nil {
				h.hostDisk[tid] = map[string]hostSnapshot{}
			}
			for i, res := range results {
				key := hostCacheKey(batch[i])
				if res.err != "" && res.at == "" {
					old := h.hostDisk[tid][key]
					old.err = res.err
					old.stale = old.at != ""
					res = old
				}
				h.hostDisk[tid][key] = res
				if j := h.jobs[tid]; j != nil {
					j.Done++
					if res.err != "" {
						j.HostFailed++
					}
				}
			}
		}()
	}
	wg.Wait()
}
