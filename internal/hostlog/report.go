package hostlog

import (
	"container/heap"
	"encoding/json"
	"math"
	"slices"
	"sort"
	"strings"
	"time"
)

type FileResult struct {
	Alias      string   `json:"file_id"`
	Bytes      int      `json:"bytes_read"`
	Ranges     []Window `json:"read_ranges"`
	Percent    *float64 `json:"-"`
	IndexBytes int      `json:"index_bytes,omitempty"`
	Duplicates []string `json:"duplicates_from,omitempty"`
	Partial    bool     `json:"partial"`
	Reasons    []string `json:"reasons"`
}

func (f *FileResult) omit(reason string) {
	f.Partial = true
	if !slices.Contains(f.Reasons, reason) {
		f.Reasons = append(f.Reasons, reason)
	}
}
func (f *FileResult) coverage(w Window) {
	if len(f.Ranges) == 0 {
		return
	}
	sort.Slice(f.Ranges, func(i, j int) bool { return f.Ranges[i].From.Before(f.Ranges[j].From) })
	dst := f.Ranges[:0]
	for _, x := range f.Ranges {
		if len(dst) == 0 || dst[len(dst)-1].To.Before(x.From) {
			dst = append(dst, x)
		} else if dst[len(dst)-1].To.Before(x.To) {
			dst[len(dst)-1].To = x.To
		}
	}
	f.Ranges = dst
	var span time.Duration
	for _, x := range dst {
		span += x.To.Sub(x.From)
	}
	n := math.Round(10000*float64(span)/float64(w.To.Sub(w.From))) / 100
	f.Percent = &n
}

type Record struct {
	Alias   string    `json:"file_id"`
	Time    time.Time `json:"time"`
	Level   string    `json:"level"`
	Event   string    `json:"event"`
	Message string    `json:"message,omitempty"`
	order   int
	offset  int64
}
type Stat struct {
	Alias     string    `json:"file_id"`
	Event     string    `json:"event"`
	Count     int       `json:"count"`
	First     time.Time `json:"first_seen"`
	Last      time.Time `json:"last_seen"`
	Seconds   float64   `json:"observed_seconds,omitempty"`
	PerMinute *float64  `json:"events_per_minute,omitempty"`
}
type Result struct {
	Version int          `json:"version"`
	Request string       `json:"request_id"`
	Files   []FileResult `json:"files"`
	Records []Record     `json:"records"`
	Stats   []Stat       `json:"event_stats"`
	Trimmed bool         `json:"trimmed,omitempty"`
}
type Analysis struct {
	Selected   int      `json:"selected_files"`
	Read       int      `json:"files_read"`
	Complete   int      `json:"files_complete"`
	Unread     int      `json:"files_unread"`
	Matches    int      `json:"matching_events"`
	Returned   int      `json:"returned_records"`
	Stats      []Stat   `json:"event_stats"`
	Coverage   string   `json:"coverage"`
	Confidence string   `json:"confidence"`
	Facts      []string `json:"facts"`
	Evidence   []Record `json:"evidence"`
	Possible   []string `json:"possible_causes"`
	Unverified []string `json:"unverified"`
	Advice     []string `json:"recommendations"`
}
type reportedFile struct {
	FileResult
	Coverage *float64 `json:"coverage_percent"`
}
type Report struct {
	Request   string `json:"request_id"`
	Host      string `json:"host_instance_id"`
	Source    string `json:"source_id"`
	FileMode  string `json:"file_mode"`
	TimeRange struct {
		Window
		Mode string `json:"mode"`
	} `json:"time_range"`
	Files    []reportedFile `json:"files"`
	Records  []Record       `json:"records"`
	Analysis Analysis       `json:"analysis"`
	Partial  bool           `json:"partial"`
	Reasons  []string       `json:"reasons"`
}

type recent []Record

func (r recent) Len() int { return len(r) }
func (r recent) Less(i, j int) bool {
	if r[i].Time.Equal(r[j].Time) {
		if r[i].order != r[j].order {
			return r[i].order > r[j].order
		}
		return r[i].offset < r[j].offset
	}
	return r[i].Time.Before(r[j].Time)
}
func (r recent) Swap(i, j int) { r[i], r[j] = r[j], r[i] }
func (r *recent) Push(x any)   { *r = append(*r, x.(Record)) }
func (r *recent) Pop() any     { a := *r; n := len(a) - 1; v := a[n]; *r = a[:n]; return v }

func match(f Filter, p Permit, e event) bool {
	if f.Level != "" && e.level != f.Level {
		return false
	}
	return f.Keyword == "" || strings.Contains(e.code, f.Keyword) || strings.Contains(e.level, f.Keyword) ||
		(slices.Contains(p.Fields, "message") && strings.Contains(messages[e.code], f.Keyword))
}

type eventKey struct {
	id, code, level string
	at              time.Time
}
type aggregate struct {
	result Result
	top    recent
	seen   map[eventKey]string
	keys   map[string]int
	parsed int
}

func (a *aggregate) add(f Filter, p Permit, e event, fr *FileResult, order int, offset int64) {
	a.parsed++
	if !match(f, p, e) {
		return
	}
	if e.id != "" {
		key := eventKey{e.id, e.code, e.level, e.at.UTC()}
		if first, ok := a.seen[key]; ok {
			if first != p.Alias && !slices.Contains(fr.Duplicates, first) {
				fr.Duplicates = append(fr.Duplicates, first)
			}
			return
		}
		if len(a.seen) >= 8192 {
			fr.omit("read_limit")
			return
		}
		a.seen[key] = p.Alias
	}
	key := p.Alias + "/" + e.code
	idx, ok := a.keys[key]
	if !ok {
		if len(a.keys) >= 256 {
			fr.omit("read_limit")
			return
		}
		idx = len(a.result.Stats)
		a.keys[key] = idx
		a.result.Stats = append(a.result.Stats, Stat{Alias: p.Alias, Event: e.code, First: e.at.UTC(), Last: e.at.UTC()})
	}
	s := &a.result.Stats[idx]
	s.Count++
	if e.at.Before(s.First) {
		s.First = e.at.UTC()
	}
	if e.at.After(s.Last) {
		s.Last = e.at.UTC()
	}
	heap.Push(&a.top, Record{Alias: p.Alias, Time: e.at.UTC(), Level: e.level, Event: e.code, order: order, offset: offset})
	if a.top.Len() > f.Limit {
		heap.Pop(&a.top)
	}
}

func (a *aggregate) finish() Result {
	sort.Sort(sort.Reverse(a.top))
	a.result.Records = []Record(a.top)
	return a.result
}

func validReason(s string) bool {
	switch s {
	case "time_boundary_unknown", "read_limit", "skipped_record", "file_unavailable", "changed", "rate_limit", "unindexed_tail", "duplicate":
		return true
	}
	return false
}
func (r *Report) mark(s string) {
	r.Partial = true
	if !slices.Contains(r.Reasons, s) {
		r.Reasons = append(r.Reasons, s)
	}
}

// Only reconstruct approved fields. No free text, paths or messages from the
// peer are copied into the caller's response.
func BuildReport(j Job, x Result) ([]byte, error) {
	if x.Version != Version || x.Request != j.Request || len(x.Files) != len(j.Files) || len(x.Records) > j.Filter.Limit || len(x.Stats) > 256 {
		return nil, ErrUnavailable
	}
	permits := map[string]Permit{}
	seconds := map[string]float64{}
	remaining := map[string]int{}
	r := Report{Request: j.Request, Host: j.Host, Source: j.Source, FileMode: j.FileMode, Reasons: []string{}, Records: []Record{}}
	r.TimeRange.Window = j.Filter.Window
	r.TimeRange.Mode = j.Filter.Mode
	a := &r.Analysis
	a.Selected = len(j.Files)
	a.Coverage = "complete"
	a.Confidence = "medium"
	a.Stats = []Stat{}
	a.Facts = []string{}
	a.Evidence = []Record{}
	a.Unverified = []string{}
	a.Advice = []string{}
	a.Possible = []string{}
	total := 0
	for _, p := range j.Files {
		permits[p.Alias] = p
	}
	for i := range x.Files {
		f := x.Files[i]
		p := j.Files[i]
		if f.Alias != p.Alias || f.IndexBytes < 0 || f.IndexBytes > f.Bytes || f.Bytes < 0 || f.Bytes > MaxRead || f.Partial != (len(f.Reasons) != 0) || len(f.Ranges) > 256 {
			return nil, ErrUnavailable
		}
		for _, alias := range f.Duplicates {
			other, ok := permits[alias]
			if !ok || !slices.Contains(other.Fields, "event_id") || !slices.Contains(p.Fields, "event_id") {
				return nil, ErrUnavailable
			}
		}
		remaining[p.Alias] = f.Bytes - f.IndexBytes
		if remaining[p.Alias] == 0 && len(f.Ranges) != 0 {
			return nil, ErrUnavailable
		}
		total += f.Bytes
		if total > MaxRead {
			return nil, ErrUnavailable
		}
		for _, s := range f.Reasons {
			if !validReason(s) {
				return nil, ErrUnavailable
			}
			r.mark(s)
		}
		for _, w := range f.Ranges {
			if !w.valid() || w.From.Before(j.Filter.From) || w.To.After(j.Filter.To) {
				return nil, ErrUnavailable
			}
		}
		f.Percent = nil
		f.coverage(j.Filter.Window)
		for _, w := range f.Ranges {
			seconds[p.Alias] += w.To.Sub(w.From).Seconds()
		}
		if f.Partial {
			delete(seconds, p.Alias)
		} else if remaining[p.Alias] > 0 && (len(f.Ranges) != 1 || !f.Ranges[0].From.Equal(j.Filter.From) || !f.Ranges[0].To.Equal(j.Filter.To)) {
			// Even a fully read file may only cover a fraction of the requested day.
			f.omit("coverage_gap")
			r.mark("coverage_gap")
		}
		r.Files = append(r.Files, reportedFile{f, f.Percent})
		if f.Bytes > f.IndexBytes {
			a.Read++
		} else {
			a.Unread++
		}
		if !f.Partial {
			a.Complete++
		}
	}
	counts := map[string]int{}
	bounds := map[string]Stat{}
	for _, s := range x.Stats {
		key := s.Alias + "/" + s.Event
		if _, ok := permits[s.Alias]; !ok || messages[s.Event] == "" || s.Count <= 0 || s.Count > MaxRead || counts[key] != 0 || !j.Filter.contains(s.First) || !j.Filter.contains(s.Last) || s.Last.Before(s.First) {
			return nil, ErrUnavailable
		}
		remaining[s.Alias] -= s.Count
		if remaining[s.Alias] < 0 {
			return nil, ErrUnavailable
		}
		counts[key] = s.Count
		bounds[key] = s
		s.Seconds = seconds[s.Alias]
		s.PerMinute = nil
		if s.Seconds > 0 {
			rate := float64(s.Count) * 60 / s.Seconds
			s.PerMinute = &rate
		}
		a.Matches += s.Count
		a.Stats = append(a.Stats, s)
	}
	for i, v := range x.Records {
		if i > 0 && v.Time.After(x.Records[i-1].Time) {
			return nil, ErrUnavailable
		}
		p, ok := permits[v.Alias]
		key := v.Alias + "/" + v.Event
		if !ok || v.Time.Before(bounds[key].First) || v.Time.After(bounds[key].Last) || !validLevel(v.Level) || v.Message != "" || counts[key] <= 0 || !j.Filter.contains(v.Time) || !match(j.Filter, p, event{level: v.Level, code: v.Event}) {
			return nil, ErrUnavailable
		}
		counts[key]--
		if slices.Contains(p.Fields, "message") {
			v.Message = messages[v.Event]
		}
		r.Records = append(r.Records, v)
	}
	if a.Matches > total || (!x.Trimmed && len(r.Records) != min(a.Matches, j.Filter.Limit)) {
		return nil, ErrUnavailable
	}
	if x.Trimmed {
		r.mark("response_limit")
	}
	if a.Matches > 1 && a.Selected > 1 {
		a.Unverified = append(a.Unverified, "缺少可信事件标识的记录分别计数，可能重复")
	}
	if a.Complete < a.Selected {
		a.Coverage = "partial"
		a.Confidence = "low"
		a.Unverified = append(a.Unverified, "未覆盖的时段或文件无法判断")
		a.Advice = append(a.Advice, "可指定更小的时间范围核对，未自动追加查询")
	}
	if a.Matches == 0 {
		a.Confidence = "low"
		a.Facts = append(a.Facts, "已检查的记录中未发现匹配项")
	} else {
		a.Facts = append(a.Facts, "已检查范围内存在匹配事件，次数见分文件统计")
		a.Unverified = append(a.Unverified, "事件的根因仍需验证，时间相近不能证明因果关系")
		a.Advice = append(a.Advice, "建议核对事件发生时段的业务上下文")
	}
	if a.Matches > len(r.Records) {
		r.mark("record_limit")
	}
	for {
		a.Returned = len(r.Records)
		a.Evidence = r.Records[:min(3, a.Returned)]
		data, err := json.Marshal(r)
		if err != nil {
			return nil, ErrUnavailable
		}
		if len(data) <= MaxReply {
			return data, nil
		}
		clear(data)
		if len(r.Records) == 0 {
			return nil, ErrLarge
		}
		r.mark("response_limit")
		r.Records = r.Records[:len(r.Records)/2]
	}
}
