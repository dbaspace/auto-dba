package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"auto-dba/internal/instoverview"
	"auto-dba/internal/promclient"
	"auto-dba/internal/store"
)

type hostSnapshot struct {
	disk                              instoverview.HostDisk
	mounts                            []instoverview.HostMount
	at, err, instance, match, attempt string
	stale                             bool
}

func hostCacheKey(r overviewRow) string {
	return strings.Join([]string{r.ID, r.EnvID, r.IDC, r.Host, r.Domain, r.Name, strings.Join(r.monitorIDCs, ",")}, "\x00")
}

// Index before applying search and environment filters. A shared alias must
// not become unique merely because another host is off screen.
type hostOwners map[string]string

func retryDiskRows(rows []overviewRow, cache map[string]hostSnapshot, now time.Time) []overviewRow {
	var retry []overviewRow
	for _, r := range rows {
		snap, ok := cache[hostCacheKey(r)]
		at, _ := time.Parse(time.RFC3339, snap.at)
		if ok && (snap.err != "" || snap.stale || now.Sub(at) > 5*time.Minute) {
			retry = append(retry, r)
		}
	}
	return retry
}

func hostIDCMap(list []store.Instance, envCodes map[string]string, defined []string) map[string][]string {
	out := map[string][]string{}
	for _, i := range list {
		if !store.IsHostInstanceType(i.DBType) {
			continue
		}
		dc := strings.ToLower(strings.TrimSpace(i.IDC))
		env := strings.ToLower(strings.TrimSpace(envCodes[i.EnvID]))
		// An explicit IDC takes precedence over a generic environment (e.g. prod).
		if dc != "" {
			env = dc
		}
		ids := append([]string{dc, env}, instoverview.StarRocksIDCAliases(env, dc, i.Tags, defined)...)
		for _, v := range ids {
			v = strings.ToLower(strings.TrimSpace(v))
			if v != "" && !slices.Contains(out[i.ID], v) {
				out[i.ID] = append(out[i.ID], v)
			}
		}
	}
	return out
}

func indexHosts(list []store.Instance) hostOwners { return indexHostsWithIDCs(list, nil) }

func indexHostsWithIDCs(list []store.Instance, idcs map[string][]string) hostOwners {
	o := hostOwners{}
	for _, i := range list {
		if !store.IsHostInstanceType(i.DBType) {
			continue
		}
		for _, alias := range hostAliases(i.Host, i.Name, instoverview.HostDisplayDomain(i.Tags, i.Domains, i.DomainName)) {
			for _, dc := range append([]string{"", strings.ToLower(strings.TrimSpace(i.IDC))}, idcs[i.ID]...) {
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
	ip := m["ip"]
	for _, label := range []string{"host_ip", "private_ip", "node_ip"} {
		if ip == "" {
			ip = m[label]
		}
	}
	return exporter{strings.TrimSpace(m["instance"]), strings.ToLower(strings.TrimSpace(m["idc"])), m["job"], ip}
}

var hostLabelPattern = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

func diskLabels(custom string) []string {
	labels := []string{"instance", "ip", "host_ip", "private_ip", "node_ip", "host", "domain", "nodename", "hostname"}
	if hostLabelPattern.MatchString(custom) && !strings.HasPrefix(custom, "__") && !slices.Contains(labels, custom) {
		labels = append(labels, custom)
	}
	return labels
}

func pickExporter(r overviewRow, sources map[exporter][]promclient.Sample) (exporter, string) {
	src, _, reason := matchDiskSource(r, sources)
	return src, reason
}

// A shared domain or ambiguous address must never select the first exporter.
func matchDiskSource(r overviewRow, sources map[exporter][]promclient.Sample) (exporter, string, string) {
	var best exporter
	var match string
	score := 0
	tie, ambiguous, mismatch, application := false, false, false, false
	host := store.HostAddrKey(r.Host)
	aliases := hostAliases(r.Host, r.Name, r.Domain)
	labels := diskLabels(r.hostLabel)
	for src, samples := range sources {
		dc := src.idc
		wrong := dc != "" && (r.IDC != "" || len(r.monitorIDCs) > 0) && !strings.EqualFold(dc, r.IDC) && !slices.Contains(r.monitorIDCs, dc)
		if r.IDC == "" && len(r.monitorIDCs) == 0 {
			dc = ""
		}
		rank, kind := 0, 0
		var via string
		conflict := false
		for _, sample := range samples {
			m := sample.Metric
			switch m["__name__"] {
			case "node_filesystem_size_bytes", "node_filesystem_avail_bytes":
				kind = 3
			case "node_uname_info", "node_cpu_seconds_total":
				kind = max(kind, 2)
			case "up":
				kind = max(kind, 1)
			}
			for _, label := range labels {
				key := store.HostAddrKey(m[label])
				if key == "" {
					continue
				}
				if net.ParseIP(key) != nil && net.ParseIP(host) != nil && key != host && label != "domain" {
					conflict = true
				}
				if owner, ok := r.owners[dc+"\x00"+key]; ok && owner != "" && owner != r.ID && (label == "instance" || label == "ip" || label == "host_ip") {
					conflict = true
				}
				if !slices.Contains(aliases, key) {
					continue
				}
				if wrong {
					if key == host {
						mismatch = true
					}
					continue
				}
				id, exists := r.owners[dc+"\x00"+key]
				if !exists {
					continue
				}
				if id == "" {
					ambiguous = true
					continue
				}
				if id != r.ID {
					continue
				}
				weight := 1
				if key == host {
					weight = 4
					if label == "instance" {
						weight++
					}
				}
				if dc != "" {
					weight++
				}
				if weight > rank {
					rank = weight
					via = label
					if dc != "" {
						via += " + IDC"
					}
				}
			}
		}
		if rank == 0 || conflict || kind == 0 {
			continue
		}
		if kind == 1 {
			application = true
			continue
		}
		if src.instance == "" && kind != 3 {
			continue
		}
		if src.instance == "" && src.ip == "" {
			continue
		}
		// Prefer the host's exact address over a domain-only hit. Compare
		// telemetry quality before using a previous match as a tie breaker.
		rank = rank*4 + kind
		rank *= 2
		if src.instance != "" && src.instance == r.cachedExporter {
			rank++
		}
		if rank > score {
			score = rank
			best = src
			match = via
			tie = false
		} else if rank == score {
			tie = true
		}
	}
	if score > 0 && !tie {
		return best, match, ""
	}
	reason := "未发现监控实例"
	switch {
	case tie:
		reason = "监控匹配不唯一"
	case mismatch:
		reason = "IDC 不匹配"
	case application:
		reason = "仅发现其他监控，缺少主机指标"
	case ambiguous:
		reason = "监控匹配不唯一"
	}
	return exporter{}, "", reason
}

const fsSelector = `{__name__=~"node_filesystem_(size|avail)_bytes",fstype!~"tmpfs|devtmpfs|overlay|squashfs|proc|sysfs|rootfs|ramfs|nsfs|cgroup2?|nfs4?|cifs|fuse[.].*"`

func diskQuery(aliases []string, discovery bool, custom string) string {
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
	if !discovery {
		return fmt.Sprintf(fsSelector+",instance=~%q}", pattern)
	}
	// Restrict all discovery metrics to this batch. Only one CPU series per node.
	var clauses []string
	for _, label := range diskLabels(custom) {
		sel := fmt.Sprintf("%s=~%q", label, pattern)
		clauses = append(clauses, fsSelector+","+sel+"}", `node_uname_info{`+sel+"}")
		if label == "instance" || label == "domain" || label == custom {
			clauses = append(clauses, `node_cpu_seconds_total{mode="idle",cpu="0",`+sel+"}", `up{`+sel+"}")
		}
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
		if metric != "node_filesystem_size_bytes" && metric != "node_filesystem_avail_bytes" {
			continue
		}
		path := s.Metric["mountpoint"]
		if path == "/boot" || path == "/boot/efi" || strings.HasPrefix(path, "/var/lib/kubelet/pods/") || strings.HasPrefix(path, "/var/lib/docker/overlay") || strings.HasPrefix(path, "/run/") || strings.HasPrefix(path, "/proc/") || strings.HasPrefix(path, "/sys/") || strings.HasPrefix(path, "/dev/") || slices.Contains([]string{"tmpfs", "overlay", "rootfs", "devtmpfs", "shm", "none"}, s.Metric["device"]) {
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
	if len(rows) == 0 {
		return nil
	}
	var aliases []string
	for _, r := range rows {
		aliases = append(aliases, hostAliases(r.Host, r.Name, r.Domain)...)
		// Cached targets narrow discovery to one round trip. Labels must still match.
		if r.cachedExporter != "" {
			aliases = append(aliases, r.cachedExporter)
		}
	}
	samples, problem := fetchDisks(cli, diskQuery(instoverview.HostAddrs(aliases), true, rows[0].hostLabel), now)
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
		src, via, reason := matchDiskSource(r, sources)
		results[i].match = via
		results[i].instance = src.instance
		if src.instance == "" {
			results[i].instance = src.ip
		}
		selected[i] = src
		results[i].err = reason
		if reason != "" {
			continue
		}
		fs := false
		for _, s := range sources[src] {
			if strings.HasPrefix(s.Metric["__name__"], "node_filesystem_") {
				fs = true
				break
			}
		}
		if !fs {
			missing = append(missing, src.instance)
		}
	}
	if len(missing) > 0 {
		extra, err := fetchDisks(cli, diskQuery(instoverview.HostAddrs(missing), false, ""), now)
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
		if snap.err == "缺少根分区指标" && len(snap.mounts) == 0 {
			snap.err = "未采集磁盘指标"
		}
		snap.match = results[i].match
		if h := rows[i].HostInfo; h != nil && h.DataDiskGB > 0 && snap.disk.Data.Size == 0 && snap.err == "" {
			snap.err = "未采集到数据盘挂载"
		}
		snap.instance = results[i].instance
		results[i] = snap
	}
	return results
}

func (h *OverviewHandler) collectHostDisk(tid string, rows []overviewRow) {
	cli, _ := h.promClientWithTimeout(10 * time.Second)
	label, _ := h.Store.GetGlobalArg("awr_prom_host_label")
	for i := range rows {
		rows[i].hostLabel = strings.TrimSpace(label)
	}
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
					if old.at == "" {
						old = res
					}
					old.err = res.err
					old.stale = old.at != ""
					res = old
				}
				res.attempt = time.Now().Format(time.RFC3339)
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
