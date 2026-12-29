package hostlog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

var instant = time.Date(2026, 12, 29, 1, 15, 0, 0, time.UTC)
var defaults = Window{instant.Add(-24 * time.Hour), instant}

const sample = "2026-12-29T01:00:00Z ERROR upstream timeout hidden-value\n"

type memoryFile struct {
	io.ReaderAt
	snap   Snapshot
	reads  [][2]int64
	closed bool
	change bool
}

func (m *memoryFile) ReadAt(p []byte, off int64) (int, error) {
	m.reads = append(m.reads, [2]int64{off, int64(len(p))})
	if m.change {
		m.snap.Inode++
	}
	return m.ReaderAt.ReadAt(p, off)
}
func (m *memoryFile) snapshot() (Snapshot, error) { return m.snap, nil }
func (m *memoryFile) Close() error                { m.closed = true; return nil }

type memoryDir struct {
	files map[string]*memoryFile
	names []string
}

func (d *memoryDir) open(s string, _ uint32) (opened, error) {
	d.names = append(d.names, s)
	f, ok := d.files[s]
	if !ok {
		return nil, ErrUnavailable
	}
	return f, nil
}
func (d *memoryDir) Close() error { return nil }
func fixture(text ...string) (*Reader, *memoryDir, Job) {
	now := func() time.Time { return instant }
	d := &memoryDir{files: map[string]*memoryFile{}}
	j := Job{Version: Version, Request: "req", Identity: Identity{"t", "u", "g", "tok"}, Target: Target{"host", "/logs/service", "agent", "orders", "r1", "m1"}, At: instant, Expires: instant.Add(time.Hour), FileMode: "all", Filter: Filter{Window: defaults, Mode: "default_24h", Limit: 50}}
	src := Source{Target: j.Target, Tenant: j.Tenant, Expires: j.Expires}
	var selected []string
	for i, v := range text {
		name := fmt.Sprintf("service%d.log", i)
		selected = append(selected, name)
		permit := Permit{fmt.Sprintf("file%d", i), []string{"time", "level", "event", "message", "event_id"}}
		m := &memoryFile{ReaderAt: strings.NewReader(v), snap: Snapshot{1, uint64(i + 1), int64(len(v)), 1}}
		d.files[name] = m
		idx := &Index{Snapshot: m.snap}
		if len(v) > 0 {
			idx.Segments = []Segment{{defaults, 0, m.snap.Size}}
		}
		src.Files = append(src.Files, FileRule{Entry: Entry{permit, name}, Zone: "UTC", Owner: new(uint32), Format: "text", Inline: idx})
		j.Files = append(j.Files, permit)
	}
	r := newReader(AgentConfig{Sources: []Source{src}, Parallel: 1, Thresholds: Thresholds{90, 1024, 90}}, now)
	r.load.load = func() (Pressure, error) { return Pressure{instant, 12, 4096, 10, true}, nil }
	r.root = func(s string) (directory, error) {
		if s != j.Directory {
			panic("unexpected directory")
		}
		return d, nil
	}
	j.Binding = selectionBinding(selected)
	return r, d, j
}
func TestHostLogInput(t *testing.T) {
	const q = `{"host_instance_id":"h","source_id":"s","directory":"/logs/a"`
	for _, extra := range []string{`,"file_names":[]`, `,"file_names":["x","x"]`, `,"file_names":["../x"]`, `,"file_names":["*.log"]`, `,"limit":0`, `,"limit":201`, `,"from":null`, `,"file_names":null`, `,"action":"modify"`, `,"limit":1,"Limit":2`, `,"keyword":"x","keyword":"y"`, `,"to":"2026-12-29T09:15:00+08:00"`, `,"from":"2026-12-26T00:00:00Z","to":"2026-12-29T00:00:00Z"`, `,"from":"2026-12-29T01:00:00Z","to":"2026-12-30T01:00:00Z"`} {
		if _, _, e := Parse(strings.NewReader(q+extra+"}"), instant); e == nil {
			t.Fatal(extra)
		}
	}
	for _, d := range []string{"", "/", "../host", "/a/../b", "/x/", "/x//a", "/*", "/x/$home"} {
		if _, _, err := Parse(strings.NewReader(strings.Replace(q+"}", "/logs/a", d, 1)), instant); err == nil {
			t.Fatal(d)
		}
	}
	if _, _, e := Parse(strings.NewReader(strings.Repeat("x", MaxBody+1)), instant); e != ErrLarge {
		t.Fatal(e)
	}
	_, f, err := Parse(strings.NewReader(q+"}"), instant)
	if err != nil || f.Window != defaults || f.Limit != 50 {
		t.Fatal(f, err)
	}
	_, f, err = Parse(strings.NewReader(q+`,"from":"2026-12-29T08:00:00+08:00","to":"2026-12-29T09:15:00+08:00"}`), instant)
	if err != nil || !f.To.Equal(instant) || f.From.Hour() != 0 || f.Mode != "explicit" {
		t.Fatal(f, err)
	}
}
func TestHostLogSelection(t *testing.T) {
	r, d, j := fixture(sample, sample, sample, sample)
	rule := Rule{Target: j.Target, Identity: j.Identity, Expires: j.Expires, Approval: "approved", Complete: true}
	for _, file := range r.sources[0].Files {
		rule.Files = append(rule.Files, file.Entry)
	}
	p := Policy{Version: Version, Audit: true, Rules: []Rule{rule}}
	q := Query{Host: j.Host, Directory: j.Directory, Source: j.Source}
	resolve := func() (Job, error) {
		job, _, err := p.Resolve(j.Identity, q, j.Filter, j.Request, j.At)
		return job, err
	}
	for _, names := range [][]string{nil, {"service1.log"}, {"service3.log", "service0.log"}} {
		d.names = nil
		q.Files = names
		job, e := resolve()
		if e != nil {
			t.Fatal(e)
		}
		job.Filter.Limit = 1
		res, e := r.Run(t.Context(), job)
		if e != nil {
			t.Fatal(e)
		}
		if len(res.Files) != len(job.Files) || len(res.Records) != 1 || len(res.Stats) != len(job.Files) {
			t.Fatal("missing files")
		}
		for _, n := range d.names {
			if names != nil && !slices.Contains(names, n) {
				t.Fatal("unexpected read", n)
			}
		}
		if names == nil && len(d.names) != 4 {
			t.Fatal(d.names)
		}
	}
	d.names = nil
	q.Files = []string{"service0.log", "missing.log"}
	if _, e := resolve(); e != ErrScope {
		t.Fatal(e)
	}
	q.Files = nil
	p.Rules[0].Complete = false
	if _, e := resolve(); e == nil {
		t.Fatal("invalid manifest")
	}
	p.Rules[0] = rule
	p.Rules = append(p.Rules, rule)
	if _, e := resolve(); e == nil {
		t.Fatal("duplicate binding")
	}
	j.Files[0].Fields = []string{"time", "level", "message"}
	if _, e := r.Run(t.Context(), j); e == nil || len(d.names) > 0 {
		t.Fatal("missing field access")
	}
}
func TestHostLogWindows(t *testing.T) {
	old := "2026-12-27T00:00:00Z ERROR old-hidden\n"
	current := "2026-12-28T01:15:00Z ERROR upstream timeout\n"
	future := "2026-12-29T01:15:00Z ERROR future\n"
	r, d, j := fixture(old + current + future)
	idx := r.sources[0].Files[0].Inline
	x, y := int64(len(old)), int64(len(old+current))
	idx.Segments = []Segment{
		{Window{defaults.From.Add(-time.Hour * 48), defaults.From}, 0, x},
		{defaults, x, y}, {Window{instant, instant.Add(time.Hour)}, y, idx.Size},
	}
	res, err := r.Run(t.Context(), j)
	f := d.files["service0.log"]
	if err != nil || len(res.Records) != 1 || !res.Records[0].Time.Equal(defaults.From) || !reflect.DeepEqual(f.reads, [][2]int64{{x, y - x}}) || !f.closed {
		t.Fatal(err, f.reads)
	}
	f.reads = nil
	j.Filter.Mode = "explicit"
	j.Filter.From = instant.Add(-time.Hour)
	if _, e := r.Run(t.Context(), j); e != ErrTime || len(f.reads) != 0 {
		t.Fatal("crossing segment", e)
	}
	r.sources[0].Files[0].Inline = nil
	d.names = nil
	if _, e := r.Run(t.Context(), j); e != ErrTime || len(d.names) != 0 {
		t.Fatal("plain file accessed", e)
	}
}
func TestHostLogIndexAndRotation(t *testing.T) {
	r, d, j := fixture(sample)
	rule := &r.sources[0].Files[0]
	data, _ := json.Marshal(rule.Inline)
	rule.IndexName = "app.idx"
	rule.Inline = nil
	d.files[rule.IndexName] = &memoryFile{ReaderAt: bytes.NewReader(data), snap: Snapshot{1, 9, int64(len(data)), 1}}
	x, err := r.Run(t.Context(), j)
	if err != nil || x.Files[0].Bytes != len(data)+len(sample) {
		t.Fatal(err)
	}
	f := d.files[rule.Name]
	f.change = true
	if _, err = r.Run(t.Context(), j); err != ErrUnavailable {
		t.Fatal(err)
	}
	f.reads = nil
	if _, err = r.Run(t.Context(), j); err != ErrTime || len(f.reads) > 0 {
		t.Fatal("stale index", err)
	}
}
func TestHostLogFormats(t *testing.T) {
	for _, tc := range []struct{ format, input, code string }{
		{"text", sample, "upstream_timeout"},
		{"java", "2026-12-29 01:01:00,000 ERROR example.Exception\n\tat hidden-value\nCaused by: connection refused\n", "connection_failed"},
		{"mysql", "2026-12-29T00:01:10Z 3 [ERROR] deadlock hidden-value\n", "lock_wait"},
		{"postgresql", "2026-12-29 01:04:02 UTC [11] LOG: duration: 200 hidden-value\n", "slow_query"},
		{"redis", "123:M 29 Dec 2026 01:07:21.000 # Background saving error hidden-value\n", "persistence_error"},
		{"nginx", "127.0.0.1 - - [29/Dec/2026:09:04:03 +0800] \"GET /hidden-value HTTP/1.1\" 502 15\n", "http_5xx"},
		{"json", `{"time":"2026-12-29T01:00:00Z","level":"ERROR","event":"timeout","secret":"hidden-value"}` + "\n", "timeout"},
	} {
		r, _, j := fixture(tc.input)
		r.sources[0].Files[0].Format = tc.format
		res, err := r.Run(t.Context(), j)
		if err != nil || len(res.Records) != 1 || res.Records[0].Event != tc.code {
			t.Fatalf("%s %v %+v", tc.format, err, res)
		}
		body, err := BuildReport(j, res)
		if err != nil || bytes.Contains(body, []byte("hidden-value")) {
			t.Fatal(tc.format, err)
		}
		j.Filter.Keyword = "hidden-value"
		res, err = r.Run(t.Context(), j)
		if err != nil || len(res.Records) > 0 {
			t.Fatal("private keyword", err)
		}
		r, _, j = fixture("unrecognized hidden-value\n")
		r.sources[0].Files[0].Format = tc.format
		if _, err := r.Run(t.Context(), j); err != ErrParse {
			t.Fatal("unsupported", err)
		}
	}
}
func TestHostLogDedupAndLimits(t *testing.T) {
	data := `{"time":"2026-12-29T01:00:00Z","event":"timeout","level":"ERROR","event_id":"unique"}` + "\n"
	r, _, j := fixture(data, data)
	for i := range r.sources[0].Files {
		r.sources[0].Files[i].Format = "json"
	}
	result, err := r.Run(t.Context(), j)
	if err != nil || len(result.Records) != 1 {
		t.Fatal("dedup", err)
	}
	r, _, j = fixture(strings.Repeat(sample, 2000), sample)
	j.Filter.Limit = 1
	res, err := r.Run(t.Context(), j)
	if err != nil {
		t.Fatal(err)
	}
	b, err := BuildReport(j, res)
	if err != nil {
		t.Fatal(err)
	}
	var report Report
	if json.Unmarshal(b, &report) != nil || report.Analysis.Matches != 2001 || report.Analysis.Returned != 1 || !report.Partial || report.Analysis.Coverage != "complete" {
		t.Fatal("limit changed statistics")
	}
	res.Records[0].Message = "hidden-value"
	if _, e := BuildReport(j, res); e == nil {
		t.Fatal("untrusted peer text")
	}
	r, _, j = fixture(sample+strings.Repeat("a", 9000)+"\n"+sample, "\x00\n", sample)
	res, err = r.Run(t.Context(), j)
	if err != nil || len(res.Records) != 3 || !res.Files[0].Partial || !res.Files[1].Partial {
		t.Fatal(err, res)
	}
}
func TestHostLogCancellation(t *testing.T) {
	r, d, j := fixture(sample)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, e := r.Run(ctx, j); !errors.Is(e, context.Canceled) || len(d.names) != 0 {
		t.Fatal(e)
	}
	r.load.load = func() (Pressure, error) { return Pressure{instant, 99, 4000, 1, true}, nil }
	if _, e := r.Run(t.Context(), j); e != ErrLoad {
		t.Fatal(e)
	}
}

type virtualLogs struct {
	line string
	peak *uint64
}

func (v virtualLogs) ReadAt(dst []byte, off int64) (int, error) {
	if v.peak != nil {
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		*v.peak = max(*v.peak, m.HeapInuse)
	}
	for i := range dst {
		dst[i] = v.line[(int64(i)+off)%int64(len(v.line))]
	}
	return len(dst), nil
}
func TestHostLogLarge(t *testing.T) {
	for _, mib := range []int64{100, 1024, 10240, 102400} {
		r, d, j := fixture(sample)
		f := d.files["service0.log"]
		idx := r.sources[0].Files[0].Inline
		size := mib << 20
		line := strings.TrimSuffix(sample, "\n") + strings.Repeat(" ", 1024-len(sample)) + "\n"
		var peak uint64
		f.ReaderAt = virtualLogs{line, &peak}
		f.snap.Size = size
		idx.Size = size
		idx.Segments[0].End = size
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		start := time.Now()
		res, e := r.Run(t.Context(), j)
		runtime.ReadMemStats(&after)
		if e != nil || len(res.Stats) != 1 || res.Stats[0].Count != 4095 || !res.Files[0].Partial || res.Files[0].Bytes != MaxRead || len(f.reads) != 64 {
			t.Fatal(e, res.Stats, len(f.reads))
		}
		for _, rd := range f.reads {
			if rd[1] > Block || rd[0] < size-MaxRead {
				t.Fatal(rd)
			}
		}
		t.Logf("%d MiB virtual: %d bytes / %d reads, %v, allocated %d bytes, sampled peak heap in use %d", mib, res.Files[0].Bytes, len(f.reads), time.Since(start), after.TotalAlloc-before.TotalAlloc, max(peak, after.HeapInuse))
	}
}
