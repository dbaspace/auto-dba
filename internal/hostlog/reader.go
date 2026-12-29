package hostlog

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"sort"
	"time"
)

// reader is deliberately constructed without any backup, HA, shell, network
// or write capability. Tests can supply virtual read-only files.
type Reader struct {
	sources []Source
	current func() bool
	root    func(string) (directory, error)
	limits  *Limiter
	load    *controller
	now     func() time.Time
}

func newReader(c AgentConfig, now func() time.Time) *Reader {
	return &Reader{sources: c.Sources, root: safeDirectory, now: now, limits: NewLimiter(c.Parallel, now),
		load: &controller{threshold: c.Thresholds, now: now, load: func() (Pressure, error) {
			p := Pressure{CPU: -1, IO: -1}
			err := LoadFile(c.HealthFile, &p)
			return p, err
		}}}
}
func (r *Reader) selectFiles(j Job) ([]FileRule, error) {
	now := r.now()
	if j.Version != Version || !identifier.MatchString(j.Request) || !j.Identity.valid() || !j.Target.valid() ||
		!j.Expires.After(now) || j.At.After(now.Add(time.Second)) || now.Sub(j.At) > Deadline ||
		!j.Filter.valid(j.At) || len(j.Files) == 0 || len(j.Files) > MaxFiles ||
		(j.FileMode != "all" && j.FileMode != "selected") {
		return nil, ErrScope
	}
	var src *Source
	for i := range r.sources {
		s := &r.sources[i]
		if s.Tenant != j.Tenant || s.Target != j.Target {
			continue
		}
		if src != nil || !s.Expires.After(now) || j.Expires.After(s.Expires) {
			return nil, ErrPolicy
		}
		src = s
	}
	if src == nil {
		return nil, ErrScope
	}
	rules := map[string]FileRule{}
	names := map[string]bool{}
	for _, f := range src.Files {
		if !f.valid() || !identifier.MatchString(f.Name) || rules[f.Alias].Name != "" || names[f.Name] || f.Owner == nil {
			return nil, ErrPolicy
		}
		names[f.Name] = true
		if f.IndexName != "" {
			if f.Inline != nil || !identifier.MatchString(f.IndexName) || names[f.IndexName] {
				return nil, ErrPolicy
			}
			names[f.IndexName] = true
		}
		rules[f.Alias] = f
	}
	var selected []string
	var files []FileRule
	for _, p := range j.Files {
		f, ok := rules[p.Alias]
		if !ok || !p.valid() {
			return nil, ErrScope
		}
		delete(rules, p.Alias)
		for _, field := range p.Fields {
			if !slices.Contains(f.Fields, field) {
				return nil, ErrScope
			}
		}
		if !slices.Contains([]string{"java", "nginx", "mysql", "postgresql", "redis", "json", "text"}, f.Format) {
			return nil, ErrParse
		}
		if f.Zone == "" || f.Zone == "Local" {
			return nil, ErrPolicy
		}
		if _, err := time.LoadLocation(f.Zone); err != nil {
			return nil, ErrPolicy
		}
		f.directory = src.Directory
		f.Permit = p
		selected = append(selected, f.Name)
		files = append(files, f)
	}
	if j.Binding != selectionBinding(selected) {
		return nil, ErrScope
	}
	return files, nil
}

type input struct {
	rule  FileRule
	file  opened
	snap  Snapshot
	parts []Segment
	out   *FileResult
	used  int
}
type budget struct {
	ctx       context.Context
	control   *controller
	quota     lease
	remaining int
	expires   time.Time
}

func (b *budget) read(f opened, buf []byte, offset int64, fr *FileResult) (int, error) {
	block, err := b.control.check(b.ctx, false)
	if err != nil {
		return 0, err
	}
	if !b.expires.After(b.control.now()) {
		return 0, ErrScope
	}
	count := min(len(buf), block, b.remaining)
	if count == 0 {
		return 0, ErrBudget
	}
	settle, err := b.quota.reserve(count)
	if err != nil {
		return 0, err
	}
	n, err := f.ReadAt(buf[:count], offset)
	settle(n)
	b.remaining -= n
	fr.Bytes += n
	if err != nil || n != count {
		return n, ErrUnavailable
	}
	return n, nil
}

func (b *budget) index(dir directory, in *input, maxBytes int) (Index, error) {
	if in.rule.Inline != nil {
		return *in.rule.Inline, nil
	}
	var idx Index
	if in.rule.IndexName == "" {
		return idx, ErrTime
	}
	f, err := dir.open(in.rule.IndexName, *in.rule.Owner)
	if err != nil {
		return idx, ErrTime
	}
	defer f.Close()
	snap, err := f.snapshot()
	if err != nil || snap.Size <= 0 || snap.Size > 128<<10 || snap.Size > int64(maxBytes) {
		return idx, ErrTime
	}
	buf := make([]byte, int(snap.Size))
	defer clear(buf)
	for off := 0; off < len(buf); {
		n, e := b.read(f, buf[off:], int64(off), in.out)
		if e != nil {
			return idx, e
		}
		off += n
	}
	again, err := f.snapshot()
	if err != nil || again != snap || Strict(buf, &idx) != nil {
		return idx, ErrTime
	}
	return idx, nil
}

func (in *input) locate(idx Index, w Window) error {
	if idx.Snapshot != in.snap || idx.Size < 0 || idx.Inode == 0 || len(idx.Segments) > 1024 {
		return ErrTime
	}
	var cursor int64
	for _, s := range idx.Segments {
		if !s.valid() || s.Start != cursor || s.End <= s.Start || s.End > in.snap.Size {
			return ErrTime
		}
		cursor = s.End
		if !s.From.Before(w.To) || !s.To.After(w.From) {
			continue
		}
		if s.From.Before(w.From) || s.To.After(w.To) {
			in.out.omit("time_boundary_unknown")
			continue
		}
		in.parts = append(in.parts, s)
	}
	if cursor < in.snap.Size {
		in.out.omit("unindexed_tail")
	}
	sort.SliceStable(in.parts, func(i, j int) bool { return in.parts[i].To.After(in.parts[j].To) })
	return nil
}

// Allocate one fair share to each eligible file before distributing unused
// capacity. A file with no relevant data never consumes another file's share.
func distribute(inputs []*input, left int) {
	for left > 0 {
		count := 0
		for _, in := range inputs {
			if in.available() > in.used {
				count++
			}
		}
		if count == 0 {
			return
		}
		share := max(1, left/count)
		for _, in := range inputs {
			n := min(share, left, in.available()-in.used)
			if n > 0 {
				in.used += n
				left -= n
			}
		}
	}
}
func (in *input) available() int {
	var total int64
	for _, s := range in.parts {
		total += s.End - s.Start
	}
	return int(min(total, MaxRead))
}

// Each cursor holds at most one unfinished line. Every selected file gets
// one block per round. Only consume bytes after rechecking their generation.
type cursor struct {
	*input
	parser                    parser
	line                      [MaxLine]byte
	size                      int
	off                       int64
	started, skip, incomplete bool
}

func (c *cursor) consume(chunk []byte, w Window) {
	for len(chunk) > 0 {
		pos := bytes.IndexByte(chunk, '\n')
		length := len(chunk)
		if pos >= 0 {
			length = pos
		}
		if !c.skip {
			if c.size+length > MaxLine {
				c.parser.invalid()
				c.skip = true
			} else {
				c.size += copy(c.line[c.size:], chunk[:length])
			}
		}
		c.off += int64(length)
		if pos < 0 {
			break
		}
		if !c.skip {
			c.parser.line(c.line[:c.size], w)
		}
		clear(c.line[:c.size])
		c.size = 0
		c.skip = false
		c.off++
		chunk = chunk[pos+1:]
	}
}
func (c *cursor) next(b *budget, buf []byte) error {
	s := c.parts[0]
	if !c.started {
		c.off = max(s.Start, s.End-int64(c.used))
		c.started = true
		c.skip = c.off != s.Start
		c.incomplete = c.skip
		if c.skip {
			c.out.omit("read_limit")
		}
	}
	if snap, e := c.file.snapshot(); e != nil || snap != c.snap {
		return ErrUnavailable
	}
	want := min(s.End-c.off, int64(len(buf)))
	n, err := b.read(c.file, buf[:want], c.off, c.out)
	defer clear(buf[:n])
	if err != nil {
		return err
	}
	if snap, e := c.file.snapshot(); e != nil || snap != c.snap {
		return ErrUnavailable
	}
	c.used -= n
	c.consume(buf[:n], s.Window)
	if c.off == s.End {
		if c.size != 0 || c.skip {
			c.parser.invalid()
		}
		c.parser.finish()
		if !c.incomplete {
			if len(c.out.Ranges) < 128 {
				c.out.Ranges = append(c.out.Ranges, s.Window)
			} else {
				c.out.omit("read_limit")
			}
		}
		clear(c.line[:c.size])
		c.size = 0
		c.parts = c.parts[1:]
		c.started = false
	}
	return nil
}
func readRounds(inputs []*input, b *budget, j Job, a *aggregate) error {
	buf := make([]byte, Block)
	defer clear(buf)
	pending := make([]*cursor, 0, len(inputs))
	for i, in := range inputs {
		loc, err := time.LoadLocation(in.rule.Zone)
		if err != nil {
			return ErrPolicy
		}
		c := &cursor{input: in}
		defer clear(c.line[:])
		c.parser = parser{format: in.rule.Format, loc: loc, permit: in.rule.Permit,
			drop: func(s string) { c.incomplete = true; c.out.omit(s) },
			emit: func(e event) { a.add(j.Filter, c.rule.Permit, e, c.out, i, c.off) },
		}
		pending = append(pending, c)
	}
	usable := 0
	for len(pending) > 0 {
		next := pending[:0]
		for _, c := range pending {
			if len(c.parts) > 0 && c.used > 0 {
				if err := c.next(b, buf); err != nil {
					if err != ErrUnavailable {
						return err
					}
					c.out.omit("changed")
					continue
				}
			}
			if len(c.parts) > 0 && c.used > 0 {
				next = append(next, c)
				continue
			}
			if len(c.parts) > 0 {
				c.out.omit("read_limit")
			}
			usable++
		}
		pending = next
	}
	if usable == 0 {
		return ErrUnavailable
	}
	for _, in := range inputs {
		in.out.coverage(j.Filter.Window)
	}
	return nil
}

func (r *Reader) Run(ctx context.Context, j Job) (Result, error) {
	var zero Result
	if r.current != nil && !r.current() {
		return zero, ErrPolicy
	}
	files, err := r.selectFiles(j)
	if err != nil {
		return zero, err
	}
	if _, err = r.load.check(ctx, true); err != nil {
		return zero, err
	}
	u, err := r.limits.begin(j)
	if err != nil {
		return zero, err
	}
	defer u.end()
	dir, err := r.root(files[0].directory)
	if err != nil {
		return zero, err
	}
	defer dir.Close()
	b := budget{ctx: ctx, control: r.load, quota: u, remaining: MaxRead, expires: j.Expires}
	a := aggregate{result: Result{Version: Version, Request: j.Request, Files: make([]FileResult, len(files)), Stats: []Stat{}}, top: recent{}, seen: map[eventKey]string{}, keys: map[string]int{}}
	var inputs []*input
	seen := map[[2]uint64]bool{}
	totalParts := 0
	for i, rule := range files {
		if ctx.Err() != nil {
			return zero, ctx.Err()
		}
		fr := &a.result.Files[i]
		*fr = FileResult{Alias: rule.Alias, Reasons: []string{}, Ranges: []Window{}}
		if rule.IndexName == "" && rule.Inline == nil {
			fr.omit("time_boundary_unknown")
			continue
		}
		f, e := dir.open(rule.Name, *rule.Owner)
		if e != nil {
			fr.omit("file_unavailable")
			continue
		}
		defer f.Close()
		snap, e := f.snapshot()
		if e != nil {
			fr.omit("file_unavailable")
			continue
		}
		key := [2]uint64{snap.Device, snap.Inode}
		if seen[key] {
			fr.omit("duplicate")
			continue
		}
		in := &input{file: f, snap: snap, rule: rule, out: fr}
		idx, e := b.index(dir, in, MaxRead/len(files))
		fr.IndexBytes = fr.Bytes
		if e != nil {
			if errors.Is(e, ErrTime) || errors.Is(e, ErrUnavailable) {
				fr.omit("time_boundary_unknown")
				continue
			}
			return zero, e
		}
		if in.locate(idx, j.Filter.Window) != nil {
			fr.omit("time_boundary_unknown")
			continue
		}
		totalParts += len(in.parts)
		if len(in.parts) == 0 && fr.Partial {
			continue
		}
		seen[key] = true
		inputs = append(inputs, in)
	}
	if len(inputs) == 0 {
		for _, fr := range a.result.Files {
			if slices.Contains(fr.Reasons, "file_unavailable") {
				return zero, ErrUnavailable
			}
		}
		return zero, ErrTime
	}
	if totalParts > 4096 {
		return zero, ErrLarge
	}
	distribute(inputs, b.remaining)
	if err := readRounds(inputs, &b, j, &a); err != nil {
		return zero, err
	}
	if a.parsed == 0 {
		for _, in := range inputs {
			if slices.Contains(in.out.Reasons, "skipped_record") {
				return zero, ErrParse
			}
		}
	}
	if ctx.Err() != nil {
		return zero, ctx.Err()
	}
	if !j.Expires.After(r.now()) {
		return zero, ErrScope
	}
	if r.current != nil && !r.current() {
		return zero, ErrPolicy
	}
	return a.finish(), nil
}
