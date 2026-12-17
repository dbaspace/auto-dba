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
