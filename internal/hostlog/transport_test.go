package hostlog

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestHostLogTransport(t *testing.T) {
	r, d, j := fixture(sample)
	agent := AgentHandler(r, "control.test")
	var tlsState *tls.ConnectionState
	client := &http.Client{Transport: roundTrip(func(req *http.Request) (*http.Response, error) {
		if req.Header.Get("Authorization") != "" || req.Header.Get("Cache-Control") != "no-store" || req.URL.Path != AgentRoute {
			t.Fatal("forwarding")
		}
		req.TLS = tlsState
		w := httptest.NewRecorder()
		agent.ServeHTTP(w, req)
		if strings.Contains(w.Body.String(), "hidden-value") || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("leak")
		}
		return w.Result(), nil
	})}
	run := func() error {
		res, e := call(t.Context(), client, "https://agent.test", j)
		if e == nil {
			_, e = BuildReport(j, res)
		}
		return e
	}
	if run() == nil {
		t.Fatal("no client certificate")
	}
	peer := &x509.Certificate{DNSNames: []string{"different.test"}}
	tlsState = &tls.ConnectionState{Version: tls.VersionTLS13, VerifiedChains: [][]*x509.Certificate{{peer}}}
	if run() == nil {
		t.Fatal("wrong client")
	}
	peer.DNSNames = []string{"control.test"}
	j.Version++
	if run() == nil {
		t.Fatal("wrong protocol")
	}
	j.Version--
	j.Agent = "other"
	if run() == nil || len(d.names) != 0 {
		t.Fatal("agent mismatch")
	}
	j.Agent = "agent"
	if err := run(); err != nil {
		t.Fatal(err)
	}
	r.sources[0].Files[0].Inline = nil
	if e := run(); e != ErrTime {
		t.Fatal("no time status", e)
	}
	for _, url := range []string{"http://agent.test", "https://agent.test/a", "https://x@agent.test", "https://agent.test"} {
		if _, e := Fetch(t.Context(), Certificates{}, Rule{Endpoint: url, Peer: "agent.test"}, j); e != ErrPolicy {
			t.Fatal(url)
		}
	}
	for status, expected := range map[int]error{302: ErrUnavailable, 404: ErrUnavailable, 413: ErrLarge, 429: ErrBudget, 503: ErrUnavailable, 504: context.DeadlineExceeded, 200: ErrLarge} {
		client.Transport = roundTrip(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}, "Cache-Control": {"no-store"}}, Body: io.NopCloser(bytes.NewReader(make([]byte, MaxReply+1)))}, nil
		})
		if err := run(); err != expected {
			t.Fatal(status, err)
		}
	}
	j.At = instant.Add(-time.Minute)
	job, _ := json.Marshal(j)
	req := httptest.NewRequest("POST", AgentRoute, bytes.NewReader(job))
	req.TLS = tlsState
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	agent.ServeHTTP(w, req)
	if w.Code != 504 {
		t.Fatal(w.Code)
	}
}
