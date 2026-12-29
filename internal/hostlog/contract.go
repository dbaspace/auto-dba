// Package hostlog implements a closed, read-only host log protocol. Only aliases,
// approved event codes and bounded metadata can cross the Agent boundary.
package hostlog

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	Route       = "/api/v1/query/host-logs"
	AgentRoute  = "/v1/host-logs/query"
	Version     = 1
	MaxBody     = 4096
	MaxReply    = 128 << 10
	MaxInternal = 96 << 10
	MaxConfig   = 1 << 20
	MaxRead     = 4 << 20
	Block       = 64 << 10
	MaxLine     = 8192
	Deadline    = 5 * time.Second
)

var (
	ErrInvalid     = errors.New("invalid_request")
	ErrPolicy      = errors.New("policy_unavailable")
	ErrScope       = errors.New("not_available")
	ErrBudget      = errors.New("rate_limit")
	ErrUnavailable = errors.New("source_unavailable")
	ErrTime        = errors.New("time_boundary_unknown")
	ErrParse       = errors.New("unsupported_format")
	ErrLoad        = errors.New("host_busy")
	ErrLarge       = errors.New("too_large")
)
var identifier = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,95}$`)

func validDir(s string) bool {
	if len(s) > 1024 || !path.IsAbs(s) || s == "/" || path.Clean(s) != s || strings.ContainsAny(s, "\\*?[]{}$~") {
		return false
	}
	return strings.IndexFunc(s, unicode.IsControl) < 0
}

// Strict checks the wire spelling as well as duplicates: encoding/json by
// itself accepts case-insensitive field names, duplicate keys and null.
func Strict(data []byte, out any) error {
	if !utf8.Valid(data) {
		return ErrInvalid
	}
	d := json.NewDecoder(bytes.NewReader(data))
	if err := checkValue(d, 0); err != nil {
		return ErrInvalid
	}
	if _, e := d.Token(); e != io.EOF {
		return ErrInvalid
	}
	d = json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(out); err != nil {
		return ErrInvalid
	}
	return nil
}
func checkValue(d *json.Decoder, depth int) error {
	if depth > 16 {
		return ErrInvalid
	}
	tok, err := d.Token()
	if err != nil || tok == nil {
		return ErrInvalid
	}
	k, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	if k != '{' && k != '[' {
		return ErrInvalid
	}
	seen := map[string]bool{}
	for d.More() {
		if k == '{' {
			v, e := d.Token()
			s, ok := v.(string)
			if e != nil || !ok || seen[s] || s == "" || strings.ToLower(s) != s {
				return ErrInvalid
			}
			seen[s] = true
		}
		if e := checkValue(d, depth+1); e != nil {
			return e
		}
	}
	_, err = d.Token()
	return err
}
func readLimited(r io.Reader, max int) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, int64(max+1)))
	if err != nil {
		return nil, ErrInvalid
	}
	if len(b) > max {
		clear(b)
		return nil, ErrLarge
	}
	return b, nil
}
func LoadFile(name string, out any) error {
	if !path.IsAbs(name) || path.Clean(name) != name || name == "/" {
		return ErrPolicy
	}
	st, e := os.Lstat(name)
	if e != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0022 != 0 || st.Size() > MaxConfig {
		return ErrPolicy
	}
	f, err := os.Open(name)
	if err != nil {
		return ErrPolicy
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !os.SameFile(st, info) {
		return ErrPolicy
	}
	b, err := readLimited(f, MaxConfig)
	if err != nil {
		return ErrPolicy
	}
	defer clear(b)
	if Strict(b, out) != nil {
		return ErrPolicy
	}
	return nil
}

type Window struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}

func (w Window) valid() bool               { return !w.From.IsZero() && w.From.Before(w.To) }
func (w Window) contains(t time.Time) bool { return !t.Before(w.From) && t.Before(w.To) }

type Query struct {
	Host      string     `json:"host_instance_id"`
	Directory string     `json:"directory"`
	Source    string     `json:"source_id"`
	Files     []string   `json:"file_names,omitempty"`
	From      *time.Time `json:"from,omitempty"`
	To        *time.Time `json:"to,omitempty"`
	Level     string     `json:"level,omitempty"`
	Keyword   string     `json:"keyword,omitempty"`
	Limit     *int       `json:"limit,omitempty"`
}
type Filter struct {
	Window
	Mode    string `json:"mode"`
	Level   string `json:"level,omitempty"`
	Keyword string `json:"keyword,omitempty"`
	Limit   int    `json:"limit"`
}

func (f Filter) valid(at time.Time) bool {
	return f.Window.valid() && !f.To.After(at) && f.To.Sub(f.From) <= 24*time.Hour &&
		(f.Mode == "explicit" || (f.Mode == "default_24h" && f.To.Equal(at) && f.To.Sub(f.From) == 24*time.Hour)) &&
		(f.Level == "" || validLevel(f.Level)) && f.Limit >= 1 && f.Limit <= 200 && utf8.RuneCountInString(f.Keyword) <= 64 && strings.IndexFunc(f.Keyword, unicode.IsControl) < 0
}
func Parse(r io.Reader, now time.Time) (Query, Filter, error) {
	var q Query
	f := Filter{Window: Window{now.Add(-24 * time.Hour), now}, Mode: "default_24h", Limit: 50}
	b, err := readLimited(r, MaxBody)
	if err != nil {
		return q, f, err
	}
	defer clear(b)
	if Strict(b, &q) != nil || !identifier.MatchString(q.Host) || !identifier.MatchString(q.Source) || !validDir(q.Directory) || (q.Files != nil && len(q.Files) == 0) {
		return q, f, ErrInvalid
	}
	seen := map[string]bool{}
	for _, name := range q.Files {
		if !identifier.MatchString(name) || seen[name] {
			return q, f, ErrInvalid
		}
		seen[name] = true
	}
	if q.From != nil || q.To != nil {
		if q.From == nil || q.To == nil {
			return q, f, ErrInvalid
		}
		f.Window = Window{q.From.UTC(), q.To.UTC()}
		f.Mode = "explicit"
	}
	if q.Limit != nil {
		f.Limit = *q.Limit
	}
	f.Keyword = q.Keyword
	f.Level = q.Level
	if !f.valid(now) {
		return q, f, ErrInvalid
	}
	return q, f, nil
}

type Identity struct {
	Tenant string `json:"tenant_id"`
	User   string `json:"user_id"`
	Grant  string `json:"grant_id"`
	Token  string `json:"token_id"`
}

func (i Identity) valid() bool {
	return identifier.MatchString(i.Tenant) && identifier.MatchString(i.User) && identifier.MatchString(i.Grant) && identifier.MatchString(i.Token)
}

type Target struct {
	Host      string `json:"host_instance_id"`
	Directory string `json:"directory"`
	Agent     string `json:"agent_id"`
	Source    string `json:"source_id"`
	Revision  string `json:"revision"`
	Manifest  string `json:"manifest"`
}

func (t Target) valid() bool {
	return identifier.MatchString(t.Host) && validDir(t.Directory) && identifier.MatchString(t.Agent) && identifier.MatchString(t.Source) && identifier.MatchString(t.Revision) && identifier.MatchString(t.Manifest)
}

type Permit struct {
	Alias  string   `json:"file_id"`
	Fields []string `json:"fields"`
}

func (p Permit) valid() bool {
	if !identifier.MatchString(p.Alias) || !slices.Contains(p.Fields, "time") || !slices.Contains(p.Fields, "level") || !slices.Contains(p.Fields, "event") {
		return false
	}
	for i, f := range p.Fields {
		if !slices.Contains([]string{"time", "level", "event", "message", "event_id"}, f) || slices.Contains(p.Fields[:i], f) {
			return false
		}
	}
	return true
}

type Entry struct {
	Permit
	Name string `json:"name"`
}
type Rule struct {
	Identity
	Target
	Approval string    `json:"approval"`
	Expires  time.Time `json:"expires"`
	Complete bool      `json:"complete"`
	Endpoint string    `json:"endpoint"`
	Peer     string    `json:"peer"`
	Files    []Entry   `json:"files"`
}
type Certificates struct {
	CA   string `json:"ca"`
	Cert string `json:"cert"`
	Key  string `json:"key"`
}
type Policy struct {
	Version   int          `json:"version"`
	Audit     bool         `json:"audit_approved"`
	Transport Certificates `json:"tls"`
	Rules     []Rule       `json:"rules,omitempty"`
	Bindings  []Binding    `json:"bindings,omitempty"`
}

// Compare the ordered physical names without sending them as path inputs.
func selectionBinding(names []string) string {
	sum := sha256.Sum256([]byte(strings.Join(names, "\x00")))
	return hex.EncodeToString(sum[:])
}

type Job struct {
	Binding string `json:"selection_binding"`
	Version int    `json:"version"`
	Request string `json:"request_id"`
	Identity
	Target
	At       time.Time `json:"accepted"`
	Expires  time.Time `json:"expires"`
	FileMode string    `json:"file_mode"`
	Files    []Permit  `json:"files"`
	Filter   Filter    `json:"filter"`
}

func (p Policy) Resolve(i Identity, q Query, f Filter, id string, at time.Time) (Job, Rule, error) {
	var rule Rule
	if !p.Ready() || !i.valid() {
		return Job{}, rule, ErrPolicy
	}
	for _, r := range p.Rules {
		if r.Identity != i || r.Host != q.Host || r.Directory != q.Directory || r.Source != q.Source {
			continue
		}
		if rule.Host != "" || !r.Target.valid() || !identifier.MatchString(r.Approval) || !r.Expires.After(at) || !r.Complete || len(r.Files) == 0 {
			return Job{}, rule, ErrPolicy
		}
		rule = r
	}
	if rule.Host == "" {
		return Job{}, rule, ErrScope
	}
	j := Job{Version: Version, Request: id, Identity: i, Target: rule.Target, At: at, Expires: rule.Expires, FileMode: "all", Filter: f}
	if q.Files != nil {
		j.FileMode = "selected"
	}
	var selected []string
	names, aliases := map[string]bool{}, map[string]bool{}
	for _, entry := range rule.Files {
		if !identifier.MatchString(entry.Name) || !entry.valid() || names[entry.Name] || aliases[entry.Alias] {
			return Job{}, rule, ErrPolicy
		}
		names[entry.Name] = true
		aliases[entry.Alias] = true
		if q.Files == nil || slices.Contains(q.Files, entry.Name) {
			selected = append(selected, entry.Name)
			j.Files = append(j.Files, entry.Permit)
		}
	}
	if len(j.Files) == 0 || q.Files != nil && len(q.Files) != len(j.Files) {
		return Job{}, rule, ErrScope
	}
	// Bound the response envelope before dispatch. Never silently truncate the selection.
	if len(j.Files) > MaxFiles {
		return Job{}, rule, ErrLarge
	}
	j.Binding = selectionBinding(selected)
	return j, rule, nil
}

const MaxFiles = 128
