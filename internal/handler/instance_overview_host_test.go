package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"auto-dba/internal/promclient"
	"auto-dba/internal/store"
)

func testHostFS(address, dc, device, path string, size, avail float64) []promclient.Sample {
	var out []promclient.Sample
	for name, v := range map[string]float64{"size": size, "avail": avail} {
		out = append(out, promclient.Sample{Metric: map[string]string{"__name__": "node_filesystem_" + name + "_bytes", "instance": address, "idc": dc, "mountpoint": path, "device": device}, Value: []interface{}{float64(1), fmt.Sprint(v)}})
	}
	return out
}

func TestOverviewHostMatching(t *testing.T) {
	list := []store.Instance{{DBType: "host", ID: "1", Host: "10.0.0.1", IDC: "bj", DomainName: "shared"}, {DBType: "host", ID: "2", Host: "10.0.0.2", IDC: "bj", DomainName: "shared"}, {DBType: "host", ID: "3", Host: "10.0.0.1", IDC: "sg"}}
	r := overviewRow{ID: "1", Host: "10.0.0.1", IDC: "bj", Domain: "shared", owners: indexHosts(list)}
	for _, tc := range []struct {
		address, dc string
		ok          bool
	}{{"shared:9100", "bj", false}, {"10.0.0.1:9100", "sg", false}, {"10.0.0.1:9100", "", false}, {"10.0.0.1:9100", "bj", true}} {
		fs := testHostFS(tc.address, tc.dc, "a", "/", 100, 20)
		src := sourceOf(fs[0].Metric)
		_, err := pickExporter(r, map[exporter][]promclient.Sample{src: fs})
		if (err == "") != tc.ok {
			t.Errorf("%+v: %s", tc, err)
		}
	}
}

func TestOverviewHostMounts(t *testing.T) {
	fs := testHostFS("host", "bj", "a", "/", 100, 20)
	fs = append(fs, testHostFS("host", "bj", "a", "/bind", 100, 20)...)
	fs = append(fs, testHostFS("host", "bj", "b", "/data", 100, 0)...)
	fs = append(fs, testHostFS("host", "bj", "c", "/data2", 300, 200)...)
	s := parseMounts(fs, time.Now())
	if s.disk.Data.Rate() != 50 || s.disk.System.Rate() != 80 || len(s.mounts) != 3 {
		t.Fatal(s)
	}
	if partial := parseMounts(fs[:len(fs)-1], time.Now()); partial.err == "" || partial.disk.Data.Size != 0 || partial.disk.System.Rate() != 80 {
		t.Fatal(partial)
	}
	if parseMounts(fs[1:], time.Now()).err == "" {
		t.Fatal("incomplete sample accepted")
	}
}

func TestOverviewHostBatches(t *testing.T) {
	var calls atomic.Int32
	var list []store.Instance
	var rows []overviewRow
	for i := 1; i <= 115; i++ {
		host := fmt.Sprintf("10.0.0.%d", i)
		list = append(list, store.Instance{DBType: "host", ID: host, Host: host})
		rows = append(rows, overviewRow{ID: host, Host: host})
	}
	owners := indexHosts(list)
	for i := range rows {
		rows[i].owners = owners
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		q := r.FormValue("query")
		if !strings.Contains(q, "node_filesystem_") {
			t.Error(q)
		}
		var samples []promclient.Sample
		for _, row := range rows {
			if strings.Contains(q, strings.ReplaceAll(row.Host, ".", `\\.`)+")") || strings.Contains(q, strings.ReplaceAll(row.Host, ".", `\\.`)+"|") {
				samples = append(samples, testHostFS(row.Host+":9100", "", "a", "/", 100, 20)...)
			}
		}
		if len(samples) > 60 {
			t.Error("oversize batch")
		}
		json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"result": samples}})
	}))
	defer srv.Close()
	h := OverviewHandler{jobs: map[string]*overviewJob{"a": {}}}
	h.sampleHostBatches("a", rows, promclient.New(promclient.Config{BaseURL: srv.URL}))
	if calls.Load() != 4 || h.jobs["a"].Done != 115 || h.jobs["a"].HostFailed != 0 {
		t.Fatal(calls.Load(), h.jobs["a"])
	}
	h.sampleHostBatches("a", rows[:1], nil)
	snap := h.hostDisk["a"][hostCacheKey(rows[0])]
	if snap.err == "" || snap.at == "" || snap.disk.System.Rate() != 80 || h.jobs["a"].HostFailed != 1 {
		t.Fatal(snap)
	}
}

func TestOverviewHostDiscoveryAndRetry(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if n == 1 {
			http.Error(w, "temporary", 503)
			return
		}
		q := r.FormValue("query")
		var samples []promclient.Sample
		if strings.Contains(q, "node_uname_info") {
			samples = append(samples, promclient.Sample{Metric: map[string]string{"__name__": "node_uname_info", "instance": "node42:9100", "nodename": "db-host", "idc": "bj"}})
		}
		if strings.Contains(q, "node42") {
			samples = append(samples, testHostFS("node42:9100", "bj", "/dev/vda", "/", 50, 50)...)
		}
		json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"result": samples}})
	}))
	defer srv.Close()
	cli := promclient.New(promclient.Config{BaseURL: srv.URL})
	owners := indexHosts([]store.Instance{{DBType: "host", ID: "a", IDC: "bj", Host: "10.0.0.1", Name: "db-host"}})
	rows := []overviewRow{{ID: "a", IDC: "bj", Host: "10.0.0.1", Name: "db-host", owners: owners}, {ID: "b", Host: "missing", owners: owners}}
	snaps := collectDiskBatch(cli, rows, time.Now())
	if calls.Load() != 3 || snaps[0].err != "" || snaps[0].disk.System.Size != 50 || snaps[0].disk.System.Rate() != 0 || snaps[1].err == "" {
		t.Fatal(calls.Load(), snaps)
	}
	rows[0].cachedExporter = snaps[0].instance
	if again := collectDiskBatch(cli, rows, time.Now()); again[0].err != "" || calls.Load() != 4 {
		t.Fatal(calls.Load(), again)
	}
}

func TestOverviewEmptyGatewayResponse(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()
	_, reason := fetchDisks(promclient.New(promclient.Config{BaseURL: srv.URL}), "vector(1)", time.Now())
	if reason != "监控网关异常（502）" || calls.Load() != 2 {
		t.Fatal(reason, calls.Load())
	}
}

func TestOverviewHostDiscoveryLabels(t *testing.T) {
	list := []store.Instance{
		{ID: "a", DBType: "host", Host: "10.0.0.1", IDC: "bj", DomainName: "shared"},
		{ID: "b", DBType: "host", Host: "10.0.0.2", IDC: "bj", DomainName: "shared"},
	}
	ids := hostIDCMap(list, nil, []string{"bj-prod", "sg"})
	row := overviewRow{ID: "a", Host: list[0].Host, Domain: "shared", IDC: "bj", owners: indexHostsWithIDCs(list, ids), monitorIDCs: ids["a"], hostLabel: "exporter_address"}
	cases := []struct{ label, dc, metric, want string }{
		{"host_ip", "bj-prod", "node_filesystem_size_bytes", ""},
		{"exporter_address", "bj", "node_uname_info", ""},
		{"node_ip", "bj", "node_cpu_seconds_total", ""},
		{"instance", "bj", "up", "仅发现其他监控，缺少主机指标"},
		{"instance", "sg", "node_uname_info", "IDC 不匹配"},
		{"unknown", "bj", "node_uname_info", "未发现监控实例"},
	}
	for _, c := range cases {
		m := map[string]string{"__name__": c.metric, "idc": c.dc, "instance": "agent:9100", c.label: row.Host}
		src := sourceOf(m)
		_, via, reason := matchDiskSource(row, map[exporter][]promclient.Sample{src: {{Metric: m}}})
		if reason != c.want || reason == "" && !strings.Contains(via, c.label) {
			t.Errorf("%+v: %s %s", c, via, reason)
		}
	}
	q := diskQuery([]string{row.Host}, true, row.hostLabel)
	for _, term := range []string{"exporter_address=~", "node_uname_info", "node_cpu_seconds_total", "up{", "host_ip=~", "fstype!~"} {
		if !strings.Contains(q, term) {
			t.Error(term)
		}
	}
	if strings.Contains(diskQuery([]string{row.Host}, true, "z} or vector(1)"), "vector") {
		t.Fatal("invalid label")
	}
}

func TestOverviewHostRetryOnly(t *testing.T) {
	now := time.Now()
	rows := []overviewRow{{ID: "fresh"}, {ID: "failed"}, {ID: "expired"}, {ID: "new"}}
	cache := map[string]hostSnapshot{
		hostCacheKey(rows[0]): {at: now.Format(time.RFC3339)},
		hostCacheKey(rows[1]): {err: "未发现监控实例"},
		hostCacheKey(rows[2]): {at: now.Add(-6 * time.Minute).Format(time.RFC3339)},
	}
	got := retryDiskRows(rows, cache, now)
	if len(got) != 2 || got[0].ID != "failed" || got[1].ID != "expired" {
		t.Fatal(got)
	}
}

func TestOverviewHostApplicationOnly(t *testing.T) {
	samples := []promclient.Sample{
		{Metric: map[string]string{"instance": "10.0.0.1:8040", "__name__": "up", "domain": "shared"}},
		{Metric: map[string]string{"instance": "10.0.0.2:9100", "__name__": "node_uname_info", "domain": "shared"}},
	}
	samples = append(samples, testHostFS("10.0.0.3:9100", "", "/dev/sda1", "/", 100, 55)...)
	samples = append(samples, testHostFS("10.0.0.3:9100", "", "tmpfs", "/tmp", 100, 1)...)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"result": samples}})
	}))
	defer srv.Close()
	var list []store.Instance
	for i := 1; i <= 3; i++ {
		host := fmt.Sprintf("10.0.0.%d", i)
		list = append(list, store.Instance{ID: host, Host: host, DBType: "host", DomainName: "shared"})
	}
	owners := indexHosts(list)
	var rows []overviewRow
	for _, i := range list {
		rows = append(rows, overviewRow{ID: i.ID, Host: i.Host, Domain: "shared", owners: owners})
	}
	got := collectDiskBatch(promclient.New(promclient.Config{BaseURL: srv.URL}), rows, time.Now())
	if got[0].err != "仅发现其他监控，缺少主机指标" || got[1].err != "未采集磁盘指标" || got[2].err != "" || got[2].disk.System.Rate() != 45 || got[2].disk.Data.Size != 0 {
		t.Fatal(got)
	}
}
