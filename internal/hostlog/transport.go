package hostlog

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"strings"
	"time"
)

func certConfig(c Certificates) (*tls.Config, *x509.CertPool, error) {
	root, err := os.ReadFile(c.CA)
	if err != nil {
		return nil, nil, ErrPolicy
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(root) {
		return nil, nil, ErrPolicy
	}
	pair, err := tls.LoadX509KeyPair(c.Cert, c.Key)
	if err != nil {
		return nil, nil, ErrPolicy
	}
	return &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{pair}, SessionTicketsDisabled: true}, pool, nil
}

func IsJSON(r *http.Request) bool {
	t, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return err == nil && t == "application/json" && len(r.Header.Values("Content-Type")) == 1 && r.Header.Get("Content-Encoding") == "" && r.URL.RawQuery == "" && !r.URL.ForceQuery
}

func call(ctx context.Context, client *http.Client, endpoint string, j Job) (Result, error) {
	var zero Result
	data, err := json.Marshal(j)
	if err != nil || len(data) > MaxInternal {
		return zero, ErrLarge
	}
	defer clear(data)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+AgentRoute, bytes.NewReader(data))
	if err != nil {
		return zero, ErrPolicy
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Cache-Control", "no-store")
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return zero, ctx.Err()
		}
		return zero, ErrUnavailable
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case 200:
	case 429:
		return zero, ErrBudget
	case 413:
		return zero, ErrLarge
	case 504:
		return zero, context.DeadlineExceeded
	case 503:
		for _, kind := range []error{ErrTime, ErrParse, ErrLoad} {
			if resp.Header.Get("X-Log-Status") == kind.Error() {
				return zero, kind
			}
		}
		return zero, ErrUnavailable
	default:
		return zero, ErrUnavailable
	}
	if resp.Header.Get("Content-Type") != "application/json" || resp.Header.Get("Cache-Control") != "no-store" {
		return zero, ErrUnavailable
	}
	body, err := readLimited(resp.Body, MaxReply)
	if err != nil {
		return zero, err
	}
	defer clear(body)
	var out Result
	if Strict(body, &out) != nil {
		return zero, ErrUnavailable
	}
	return out, nil
}

func requireController(cfg *tls.Config, ca *x509.CertPool) {
	cfg.MinVersion = tls.VersionTLS13
	cfg.ClientAuth = tls.RequireAndVerifyClientCert
	cfg.ClientCAs = ca
}
func requireAgent(cfg *tls.Config, ca *x509.CertPool, peer string) {
	cfg.MinVersion = tls.VersionTLS13
	cfg.RootCAs = ca
	cfg.ServerName = peer
}
func Fetch(ctx context.Context, c Certificates, r Rule, j Job) (Result, error) {
	u, err := url.Parse(r.Endpoint)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Hostname() == "" || !identifier.MatchString(r.Peer) || r.Endpoint != "https://"+u.Host {
		return Result{}, ErrPolicy
	}
	cfg, ca, err := certConfig(c)
	if err != nil {
		return Result{}, err
	}
	requireAgent(cfg, ca, r.Peer)
	tr := &http.Transport{TLSClientConfig: cfg, DisableCompression: true, DisableKeepAlives: true, MaxResponseHeaderBytes: 8192}
	defer tr.CloseIdleConnections()
	return call(ctx, &http.Client{Transport: tr, Timeout: Deadline, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, r.Endpoint, j)
}

func AgentHandler(reader *Reader, controller string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		defer func() {
			if recover() != nil {
				w.WriteHeader(http.StatusServiceUnavailable)
			}
		}()
		if r.TLS == nil || r.TLS.Version != tls.VersionTLS13 || len(r.TLS.VerifiedChains) == 0 || len(r.TLS.VerifiedChains[0]) == 0 || r.TLS.VerifiedChains[0][0].VerifyHostname(controller) != nil {
			w.WriteHeader(403)
			return
		}
		if r.Method != "POST" || r.URL.EscapedPath() != AgentRoute || !IsJSON(r) || r.Header.Get("Authorization") != "" {
			w.WriteHeader(400)
			return
		}
		payload, err := readLimited(r.Body, MaxInternal)
		if err != nil {
			w.WriteHeader(413)
			return
		}
		defer clear(payload)
		var j Job
		if Strict(payload, &j) != nil {
			w.WriteHeader(400)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), min(Deadline, j.At.Add(Deadline).Sub(reader.now())))
		defer cancel()
		result, err := reader.Run(ctx, j)
		if err != nil {
			switch {
			case errors.Is(err, ErrBudget):
				w.WriteHeader(429)
			case errors.Is(err, ErrLarge):
				w.WriteHeader(413)
			case err == ErrTime || err == ErrLoad || err == ErrParse:
				w.Header().Set("X-Log-Status", err.Error())
				w.WriteHeader(503)
			case ctx.Err() != nil:
				w.WriteHeader(504)
			default:
				w.WriteHeader(503)
			}
			return
		}
		encoded, err := encodeResult(result)
		if err != nil {
			w.WriteHeader(503)
			return
		}
		defer clear(encoded)
		if len(encoded) == 0 {
			w.WriteHeader(413)
			return
		}
		if ctx.Err() != nil {
			w.WriteHeader(504)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(encoded)
	})
}

func encodeResult(x Result) ([]byte, error) {
	for {
		b, err := json.Marshal(x)
		if err != nil || len(b) <= MaxReply {
			return b, err
		}
		clear(b)
		if len(x.Records) == 0 {
			return nil, nil
		}
		x.Trimmed = true
		x.Records = x.Records[:len(x.Records)/2]
	}
}

func Serve(configFile string) error {
	var c AgentConfig
	if LoadFile(configFile, &c) != nil || c.Version != Version || c.Controller == "" || len(c.Sources) == 0 || c.HealthFile == "" || !c.Thresholds.valid() || c.Parallel < 1 || c.Parallel > 2 || !supported() {
		return ErrPolicy
	}
	host, _, err := net.SplitHostPort(c.Listen)
	if err != nil || net.ParseIP(host) == nil || net.ParseIP(host).IsUnspecified() || strings.Contains(c.Controller, "*") {
		return ErrPolicy
	}
	cfg, pool, err := certConfig(c.TLS)
	if err != nil {
		return err
	}
	requireController(cfg, pool)
	reader := newReader(c, time.Now)
	// A replaced, missing or invalid Agent configuration disables this
	// process until it is restarted with the approved new generation.
	reader.current = func() bool {
		var next AgentConfig
		return LoadFile(configFile, &next) == nil && reflect.DeepEqual(c, next)
	}
	srv := &http.Server{Addr: c.Listen, Handler: AgentHandler(reader, c.Controller), TLSConfig: cfg,
		ReadTimeout: Deadline, ReadHeaderTimeout: 2 * time.Second, WriteTimeout: Deadline, IdleTimeout: Deadline, MaxHeaderBytes: 8192, ErrorLog: log.New(io.Discard, "", 0)}
	srv.SetKeepAlivesEnabled(false)
	return srv.ListenAndServeTLS("", "")
}
