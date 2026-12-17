package dbprobe

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"auto-dba/internal/store"
	ch "github.com/ClickHouse/clickhouse-go/v2"
)

func TestClickHouseProtocolMapping(t *testing.T) {
	for _, tc := range []struct {
		mode      string
		port      int
		want      string
		effective int
	}{
		{"", 9000, "http", 8123}, {"", 9440, "http", 8123}, {"", 9009, "http", 8123}, {"", 18080, "http", 18080},
		{"auto", 9000, "native", 9000}, {"auto", 9440, "native_tls", 9440}, {"auto", 8123, "http", 8123}, {"auto", 8443, "https", 8443},
		{"auto", 9009, "", 0}, {"auto", 18080, "", 0}, {"invalid", 9000, "", 0},
		{"native", 19000, "native", 19000}, {"native_tls", 19440, "native_tls", 19440}, {"https", 9443, "https", 9443}, {"http", 18080, "http", 18080},
	} {
		inst := store.Instance{Port: tc.port}
		if tc.mode != "" {
			inst.Tags = []string{"clickhouse_protocol=" + tc.mode}
		}
		ep, err := clickHouseTarget(&inst, "db")
		if tc.want == "" {
			if err == nil {
				t.Fatal(tc)
			}
			continue
		}
		if err != nil || ep.protocol != tc.want || ep.address != fmt.Sprintf("db:%d", tc.effective) {
			t.Fatal(tc, ep, err)
		}
	}
}
func TestClickHouseProtocolPersistence(t *testing.T) {
	old := store.Instance{Port: 9000, DBType: "clickhouse"}
	inst := old
	if err := PrepareClickHouseProtocol(&inst, &old); err != nil || len(inst.Tags) != 0 {
		t.Fatal("changed historical instance", inst.Tags, err)
	}
	if err := PrepareClickHouseProtocol(&inst, nil); err != nil || len(inst.Tags) != 1 || inst.Tags[0] != "clickhouse_protocol=auto" {
		t.Fatal(inst.Tags, err)
	}
	old.Tags = []string{"clickhouse_protocol=native_tls"}
	inst.Tags = []string{"idc=test"}
	if err := PrepareClickHouseProtocol(&inst, &old); err != nil || len(inst.Tags) != 2 || inst.Tags[1] != old.Tags[0] {
		t.Fatal(inst.Tags, err)
	}
	inst.Tags = append(inst.Tags, "clickhouse_protocol=http")
	if err := PrepareClickHouseProtocol(&inst, &old); err == nil {
		t.Fatal("ambiguous protocol")
	}
}
func TestClickHouseNoRedirectOrAuthFallback(t *testing.T) {
	for _, status := range []int{301, 401, 403} {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.Header().Set("Location", "/elsewhere")
			http.Error(w, "sensitive internal detail", status)
		}))
		inst := store.Instance{DBType: "clickhouse", Host: "127.0.0.1", Port: srv.Listener.Addr().(*net.TCPAddr).Port, Tags: []string{"clickhouse_protocol=http"}}
		err := CheckClickHouseConnection(t.Context(), &inst, "sensitive")
		srv.Close()
		if hits.Load() != 1 || err == nil || strings.Contains(err.Error(), "sensitive") {
			t.Fatal(status, hits.Load(), err)
		}
	}
}
func TestClickHouseTLSVerification(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("untrusted TLS request reached handler") }))
	defer srv.Close()
	for _, p := range []string{"https", "native_tls"} {
		inst := store.Instance{DBType: "clickhouse", Host: "127.0.0.1", Port: srv.Listener.Addr().(*net.TCPAddr).Port, Tags: []string{"clickhouse_protocol=" + p}}
		if err := CheckClickHouseConnection(t.Context(), &inst, ""); err == nil || !strings.Contains(err.Error(), "证书") {
			t.Error(p, err)
		}
	}
}
func TestClickHouseDiagnostics(t *testing.T) {
	ep := clickHouseEndpoint{"native", "db:9000"}
	for _, tc := range []struct {
		err  error
		want string
	}{
		{context.DeadlineExceeded, "超时"}, {&ch.Exception{Code: 516}, "认证失败"}, {&ch.Exception{Code: 497}, "权限不足"}, {x509.UnknownAuthorityError{}, "证书"}, {errors.New("unexpected packet"), "协议"},
	} {
		err := ep.diagnose(tc.err)
		if !strings.Contains(err.Error(), "db:9000") || !strings.Contains(err.Error(), tc.want) {
			t.Fatal(err)
		}
	}
}
