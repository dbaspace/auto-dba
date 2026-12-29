package hostlog

import (
	"bytes"
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Free-form log text never becomes output, even on parser errors.
var messages = map[string]string{
	"upstream_timeout": "上游响应超时", "timeout": "请求超时", "connection_failed": "连接异常",
	"lock_wait": "发生锁等待", "slow_query": "慢查询", "exception": "应用异常",
	"out_of_memory": "内存不足", "persistence_error": "持久化异常", "error": "错误事件",
	"warning": "警告事件", "info": "一般事件",
	"http_2xx": "HTTP 成功响应", "http_3xx": "HTTP 重定向", "http_4xx": "HTTP 客户端错误", "http_5xx": "HTTP 服务端错误",
	"http_slow": "HTTP 请求耗时超过一秒",
}

func validLevel(s string) bool {
	switch s {
	case "ERROR", "WARN", "INFO", "DEBUG", "TRACE", "FATAL":
		return true
	}
	return false
}

type event struct {
	at              time.Time
	level, code, id string
}
type parser struct {
	format      string
	loc         *time.Location
	permit      Permit
	emit        func(event)
	drop        func(string)
	pending     *event
	lines, size int
	bad         bool
}

func (p *parser) finish() {
	if p.pending != nil {
		if !p.bad {
			p.emit(*p.pending)
		}
		p.pending = nil
	}
	p.lines = 0
	p.size = 0
	p.bad = false
}
func (p *parser) invalid() {
	p.bad = true
	p.drop("skipped_record")
}

var (
	timestamp = regexp.MustCompile(`^(?:# Time: )?\[?(\d{4}-\d\d-\d\d[T ]\d\d:\d\d:\d\d(?:[.,]\d{1,9})?(?:Z|[+-]\d\d:\d\d)?)(?:\]|\s)+(.+)$`)
	severity  = regexp.MustCompile(`(?:^|[\s\[])(ERROR|WARN(?:ING)?|INFO|DEBUG|FATAL|TRACE|LOG|NOTICE|CRITICAL)(?:\]|:|\s|$)`)
	nginxLine = regexp.MustCompile(`\[([0-9]{2}/[A-Za-z]{3}/[0-9]{4}:[0-9:]{8} [+-][0-9]{4})\] "[^"]*" ([2345])[0-9]{2} `)
	redisLine = regexp.MustCompile(`^\d+:[A-Z] (\d{2} [A-Za-z]{3} \d{4} [\d:.]+) ([*#.-]) (.*)$`)
)

func classify(text, level string) string {
	s := strings.ToLower(text)
	switch {
	case strings.Contains(s, "upstream") && (strings.Contains(s, "timeout") || strings.Contains(s, "timed out")):
		return "upstream_timeout"
	case strings.Contains(s, "lock wait") || strings.Contains(s, "deadlock") || strings.Contains(s, "waiting for lock"):
		return "lock_wait"
	case strings.Contains(s, "out of memory") || strings.Contains(s, "outofmemory") || strings.Contains(s, "oom command"):
		return "out_of_memory"
	case strings.Contains(s, "misconf") || strings.Contains(s, "background saving error") || strings.Contains(s, "aof error"):
		return "persistence_error"
	case strings.Contains(s, "timeout") || strings.Contains(s, "timed out"):
		return "timeout"
	case strings.Contains(s, "connection refused") || strings.Contains(s, "connection reset") || strings.Contains(s, "could not connect") || strings.Contains(s, "connection failed"):
		return "connection_failed"
	case strings.Contains(s, "slow query") || strings.Contains(s, "duration:") || strings.Contains(s, "query_time:"):
		return "slow_query"
	case strings.Contains(s, "exception"):
		return "exception"
	case level == "ERROR" || level == "FATAL":
		return "error"
	case level == "WARN":
		return "warning"
	}
	return "info"
}

// Parse a zone-less producer timestamp only if it denotes one unique
// instant. A DST gap normalizes to another wall time, a fold has two offsets.
func wallTime(layout, s string, loc *time.Location) (time.Time, error) {
	stamp, err := time.ParseInLocation(layout, s, time.UTC)
	if err != nil {
		return time.Time{}, err
	}
	local, err := time.ParseInLocation(layout, s, loc)
	if err != nil {
		return time.Time{}, err
	}
	_, off := local.Zone()
	if !stamp.Equal(local.Add(time.Duration(off) * time.Second)) {
		return time.Time{}, ErrTime
	}
	for _, d := range []time.Duration{-24 * time.Hour, 24 * time.Hour} {
		_, other := local.Add(d).Zone()
		if off == other {
			continue
		}
		alt := local.Add(time.Duration(off-other) * time.Second)
		if _, actual := alt.Zone(); actual == other {
			return time.Time{}, ErrTime
		}
	}
	return local, nil
}

func (p *parser) parse(line []byte) (event, bool) {
	var e event
	s := string(line)
	switch p.format {
	case "json":
		var j struct {
			Time  time.Time `json:"time"`
			Level string    `json:"level"`
			Event string    `json:"event"`
			ID    string    `json:"event_id"`
		}
		if json.Unmarshal(line, &j) != nil || j.Time.IsZero() || !validLevel(j.Level) || messages[j.Event] == "" {
			return e, false
		}
		e.at = j.Time
		e.level = j.Level
		e.code = j.Event
		if slices.Contains(p.permit.Fields, "event_id") && identifier.MatchString(j.ID) {
			e.id = j.ID
		}
		return e, true
	case "nginx":
		m := nginxLine.FindStringSubmatch(s)
		if m == nil {
			return e, false
		}
		t, err := time.Parse("02/Jan/2006:15:04:05 -0700", m[1])
		if err != nil {
			return e, false
		}
		e.at = t
		e.level = map[string]string{"2": "INFO", "3": "INFO", "4": "WARN", "5": "ERROR"}[m[2]]
		e.code = "http_" + m[2] + "xx"
		if i := strings.LastIndex(s, " rt="); i >= 0 {
			if n, er := strconv.ParseFloat(s[i+4:], 64); er == nil && n > 1 {
				e.code = "http_slow"
			}
		}
		return e, true
	case "redis":
		if m := redisLine.FindStringSubmatch(s); m != nil {
			t, err := wallTime("02 Jan 2006 15:04:05", m[1], p.loc)
			if err != nil {
				return e, false
			}
			e.at = t
			e.level = "INFO"
			if m[2] == "#" {
				e.level = "WARN"
			}
			e.code = classify(m[3], e.level)
			return e, true
		}
	}
	m := timestamp.FindStringSubmatch(s)
	if m == nil {
		return e, false
	}
	ts := strings.Replace(m[1], ",", ".", 1)
	if strings.HasPrefix(m[2], "UTC ") && !strings.HasSuffix(ts, "Z") && !strings.ContainsAny(ts[11:], "+-") {
		ts += "Z"
	}
	ts = strings.Replace(ts, " ", "T", 1)
	t, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		t, err = wallTime("2006-01-02T15:04:05", ts, p.loc)
	}
	if err != nil {
		return e, false
	}
	e.at = t
	sev := severity.FindStringSubmatch(strings.ToUpper(m[2]))
	if sev == nil {
		return e, false
	}
	e.level = sev[1]
	switch e.level {
	case "WARNING":
		e.level = "WARN"
	case "LOG", "NOTICE":
		e.level = "INFO"
	case "CRITICAL":
		e.level = "FATAL"
	}
	e.code = classify(m[2], e.level)
	return e, true
}

func (p *parser) line(line []byte, w Window) {
	line = bytes.TrimSuffix(line, []byte{'\r'})
	if len(line) > MaxLine || !utf8.Valid(line) || bytes.IndexFunc(line, func(r rune) bool { return r != '\t' && unicode.IsControl(r) }) >= 0 {
		p.invalid()
		return
	}
	if e, ok := p.parse(line); ok {
		p.finish()
		if !w.contains(e.at) {
			p.invalid()
			return
		}
		p.pending = &e
		p.lines = 1
		p.size = len(line) + 1
		if p.format != "java" && p.format != "mysql" {
			p.finish()
		}
		return
	}
	if p.pending != nil && (p.format == "java" || p.format == "mysql") {
		s := strings.TrimSpace(string(line))
		p.lines++
		p.size += len(line) + 1
		if p.lines > 64 || p.size > Block {
			p.invalid()
			return
		}
		if p.format == "java" && (strings.HasPrefix(s, "at ") || strings.HasPrefix(s, "... ") || strings.HasPrefix(s, "Caused by:") || strings.HasPrefix(s, "Suppressed:")) {
			if strings.HasPrefix(s, "Caused by:") {
				code := classify(s, p.pending.level)
				if code != "error" && code != "info" {
					p.pending.code = code
				}
			}
			return
		}
		if p.format == "mysql" && strings.HasPrefix(s, "# Query_time:") {
			p.pending.code = "slow_query"
			return
		}
	}
	p.invalid()
}
