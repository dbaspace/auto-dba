package hostlog

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

func reportFor(t *testing.T, j Job, r Result) Report {
	t.Helper()
	data, e := BuildReport(j, r)
	if e != nil {
		t.Fatal(e)
	}
	var out Report
	if json.Unmarshal(data, &out) != nil || len(data) > MaxReply || bytes.Contains(data, []byte("hidden-value")) {
		t.Fatal("unsafe reply")
	}
	return out
}

func TestHostLogCoverage(t *testing.T) {
	r, d, j := fixture(sample, sample, sample, sample)
	delete(d.files, "service1.log")
	r.sources[0].Files[2].Inline = nil
	stale := &r.sources[0].Files[3].Inline.Segments[0]
	stale.To = defaults.From
	stale.From = stale.To.Add(-time.Hour)
	res, err := r.Run(t.Context(), j)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.files["service3.log"].reads) != 0 || slices.Contains(d.names, "service2.log") {
		t.Fatal("stale file read")
	}
	out := reportFor(t, j, res)
	a := out.Analysis
	if a.Selected != 4 || a.Read != 1 || a.Unread != 3 || a.Matches != 1 || a.Coverage != "partial" || a.Confidence != "low" || len(a.Possible) > 0 || len(a.Evidence) != 1 || len(a.Unverified) == 0 || len(a.Advice) == 0 {
		t.Fatal("incomplete coverage")
	}
	if out.Files[1].Coverage != nil || !slices.Contains(out.Files[1].Reasons, "file_unavailable") {
		t.Fatal("missing file")
	}
	f := FileResult{Ranges: []Window{
		{instant.Add(-5 * time.Minute), instant}, {instant.Add(-2 * time.Minute), instant}, {instant.Add(-10 * time.Minute), instant.Add(-9 * time.Minute)},
	}}
	f.coverage(defaults)
	if len(f.Ranges) != 2 || f.Percent == nil || *f.Percent != 0.42 {
		t.Fatal("overlapping time ranges")
	}
	r, d, j = fixture(sample, sample)
	d.files["service0.log"].change = true
	res, err = r.Run(t.Context(), j)
	if err != nil || len(res.Records) != 1 || res.Records[0].Alias != "file1" || !slices.Contains(res.Files[0].Reasons, "changed") {
		t.Fatal("rotation", err)
	}
	j.Filter.Level = "DEBUG"
	res, err = r.Run(t.Context(), j)
	if err != nil {
		t.Fatal(err)
	}
	out = reportFor(t, j, res)
	if out.Analysis.Matches != 0 || len(out.Analysis.Possible) > 0 || len(out.Analysis.Facts) != 1 || !out.Partial {
		t.Fatal("no evidence")
	}
}

func TestHostLogFieldPolicy(t *testing.T) {
	r, d, j := fixture(sample, sample)
	j.Files = j.Files[:1]
	j.Binding = selectionBinding([]string{"service0.log"})
	j.Files[0].Fields = []string{"time", "level", "event"}
	j.Filter.Keyword = messages["upstream_timeout"]
	result, e := r.Run(t.Context(), j)
	if e != nil || len(result.Records) != 0 || !slices.Equal(d.names, []string{"service0.log"}) {
		t.Fatal("hidden field")
	}
	j.Filter.Keyword = "timeout"
	result, e = r.Run(t.Context(), j)
	if e != nil || reportFor(t, j, result).Records[0].Message != "" {
		t.Fatal("response fields")
	}
	for _, tc := range []string{"directory", "manifest", "source", "alias", "revision", "scope", "empty", "expired", "mapping"} {
		r, d, j := fixture(sample)
		switch tc {
		case "directory":
			j.Directory += "/child"
		case "manifest":
			j.Manifest = "m2"
		case "source":
			j.Source = "extra"
		case "alias":
			j.Files[0].Alias = "extra"
		case "revision":
			j.Revision = "r2"
		case "scope":
			j.Files[0].Fields = append(j.Files[0].Fields, "extra")
		case "empty":
			j.Files = nil
		case "expired":
			j.Expires = instant
		case "mapping":
			r.sources[0].Files[0].Name = "replacement.log"
		}
		r.root = func(string) (directory, error) { t.Fatal("unauthorized filesystem access"); return nil, nil }
		if _, e := r.Run(t.Context(), j); e == nil || len(d.names) != 0 {
			t.Fatal(tc)
		}
	}
}

func TestHostLogMultiline(t *testing.T) {
	// Start the stack trace near a block boundary, then put an older event after it.
	prefix := strings.Repeat("2026-12-29T01:00:00Z INFO "+strings.Repeat("x", 997)+"\n", 63)
	line := "2026-12-29T01:02:01Z ERROR example.Exception\n    at " + strings.Repeat("x", 1200) + "\nCaused by: connection refused\n"
	r, _, j := fixture(prefix + line + sample)
	r.sources[0].Files[0].Format = "java"
	j.Filter.Level = "ERROR"
	res, e := r.Run(t.Context(), j)
	if e != nil || len(res.Records) != 2 || res.Records[0].Event != "connection_failed" || res.Files[0].Partial {
		t.Fatal("multiline", e)
	}
	r, _, j = fixture("    at hidden\n"+line+strings.Repeat("    at hidden\n", 64)+sample+"unfinished", string([]byte{255, 10}), sample)
	r.sources[0].Files[0].Format = "java"
	res, e = r.Run(t.Context(), j)
	if e != nil || !res.Files[0].Partial || !res.Files[1].Partial || len(res.Records) != 1 || res.Records[0].Alias != "file2" {
		t.Fatal("partial stack", e)
	}
}

type traceReader struct {
	name  string
	order *[]string
	virtualLogs
}

func (v traceReader) ReadAt(dst []byte, off int64) (int, error) {
	*v.order = append(*v.order, v.name)
	return v.virtualLogs.ReadAt(dst, off)
}
func TestHostLogRoundRobin(t *testing.T) {
	r, d, j := fixture(sample, sample, sample, sample)
	var order []string
	for i, rule := range r.sources[0].Files {
		line := strings.TrimSuffix(sample, "\n") + strings.Repeat(" ", 1024-len(sample)) + "\n"
		file := d.files[rule.Name]
		file.ReaderAt = traceReader{rule.Alias, &order, virtualLogs{line, nil}}
		file.snap.Size = 10 << 30
		idx := r.sources[0].Files[i].Inline
		idx.Size = file.snap.Size
		idx.Segments[0].End = idx.Size
	}
	j.Filter.Keyword = "missing"
	x, e := r.Run(t.Context(), j)
	if e != nil || len(order) != 64 {
		t.Fatal(e, len(order))
	}
	for i, s := range order {
		if s != j.Files[i%4].Alias {
			t.Fatal("unfair scheduling")
		}
	}
	out := reportFor(t, j, x)
	for _, file := range out.Files {
		if file.Bytes != MaxRead/4 || file.Coverage != nil || !file.Partial {
			t.Fatal("assumed full day")
		}
	}
	if !out.Partial || out.Analysis.Matches != 0 || out.Analysis.Coverage != "partial" {
		t.Fatal("unsafe conclusion")
	}
}

func TestHostLogPeerLimits(t *testing.T) {
	r, _, j := fixture(sample)
	x, err := r.Run(t.Context(), j)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"alias", "window", "bytes", "reason", "code", "count", "record", "version", "missing"} {
		enc, _ := json.Marshal(x)
		var v Result
		if Strict(enc, &v) != nil {
			t.Fatal("wire")
		}
		switch bad {
		case "alias":
			v.Files[0].Alias = "extra"
		case "window":
			v.Files[0].Ranges[0].To = instant.Add(time.Hour)
		case "bytes":
			v.Files[0].Bytes = MaxRead + 1
		case "reason":
			v.Files[0].Partial = true
			v.Files[0].Reasons = []string{"extra"}
		case "code":
			v.Stats[0].Event = "extra"
		case "count":
			v.Stats[0].Count = -1
		case "record":
			v.Records[0].Time = instant
		case "version":
			v.Version = 0
		case "missing":
			v.Files = nil
		}
		if _, e := BuildReport(j, v); e == nil {
			t.Fatal(bad)
		}
	}
	rec := x.Records[0]
	rec.Alias = strings.Repeat("a", 96)
	for i := 0; i < 1200; i++ {
		x.Records = append(x.Records, rec)
	}
	data, err := encodeResult(x)
	var trimmed Result
	if err != nil || len(data) > MaxReply || Strict(data, &trimmed) != nil || !trimmed.Trimmed || len(trimmed.Stats) != 1 {
		t.Fatal("response size")
	}
}
