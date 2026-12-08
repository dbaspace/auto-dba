package dbprobe

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// 与老项目对齐的代码默认值；运行时以全局参数为准。
const (
	DefaultQueryLimit = 1000
	MaxQueryLimit     = 10000
)

var (
	reTailLimitNum    = regexp.MustCompile(`(?i)\s+LIMIT\s+(\d+)\s*;?\s*$`)
	reTailLimitOffset = regexp.MustCompile(`(?i)\s+LIMIT\s+(\d+)\s+OFFSET\s+(\d+)\s*;?\s*$`)
	reTailLimitComma  = regexp.MustCompile(`(?i)\s+LIMIT\s+(\d+)\s*,\s*(\d+)\s*;?\s*$`)
)

const patSelectLimitHint = "PAT 查询的 SELECT 必须在语句末尾写 LIMIT，例如 LIMIT 100"
const patOffsetHint = "PAT 查询不允许使用 OFFSET 翻页"

// EnsureQueryLimitResult 改写后的 SQL 与生效行数上限。
type EnsureQueryLimitResult struct {
	SQL          string // 改写后（limit 小写）
	AppliedLimit int    // 本语句实际 limit
	MaxLimit     int    // 硬顶（文案「最大查询」）
	DefaultLimit int
}

const exportLimitSanityMax = 1000000

// EnsureQueryLimit 对 SELECT/WITH 注入或钳制 limit（统一小写关键字）。
// SHOW/EXPLAIN/DESC 不改写，AppliedLimit 仍返回 maxN 供扫描上限使用。
func EnsureQueryLimit(raw string, defaultN, maxN int) EnsureQueryLimitResult {
	if defaultN <= 0 {
		defaultN = DefaultQueryLimit
	}
	if maxN <= 0 {
		maxN = MaxQueryLimit
	}
	return ensureSelectLimit(raw, defaultN, maxN, 100000)
}

// EnsureExportLimit 同 EnsureQueryLimit，供 DQL 导出；硬顶可达 100 万。
func EnsureExportLimit(raw string, defaultN, maxN int) EnsureQueryLimitResult {
	if defaultN <= 0 {
		defaultN = DefaultExportLimit
	}
	if maxN <= 0 {
		maxN = MaxExportLimit
	}
	return ensureSelectLimit(raw, defaultN, maxN, exportLimitSanityMax)
}

// RewriteTailLimit 只改写语句末尾已有的 LIMIT 行数。没有末尾 LIMIT 时不追加，避免变成两个 LIMIT。
func RewriteTailLimit(raw string, n int) (string, bool) {
	if n <= 0 {
		n = 1
	}
	s := strings.TrimSpace(raw)
	if s == "" {
		return s, false
	}
	semi := strings.HasSuffix(s, ";")
	body := strings.TrimSpace(strings.TrimSuffix(s, ";"))
	switch {
	case reTailLimitOffset.MatchString(body):
		m := reTailLimitOffset.FindStringSubmatch(body)
		off := m[2]
		body = strings.TrimSpace(reTailLimitOffset.ReplaceAllString(body, ""))
		body = fmt.Sprintf("%s limit %d offset %s", body, n, off)
	case reTailLimitComma.MatchString(body):
		m := reTailLimitComma.FindStringSubmatch(body)
		off := m[1]
		body = strings.TrimSpace(reTailLimitComma.ReplaceAllString(body, ""))
		body = fmt.Sprintf("%s limit %s, %d", body, off, n)
	case reTailLimitNum.MatchString(body):
		body = strings.TrimSpace(reTailLimitNum.ReplaceAllString(body, ""))
		body = fmt.Sprintf("%s limit %d", body, n)
	default:
		return s, false
	}
	if semi {
		body += ";"
	}
	return body, true
}

// ParseSQLTailLimit 解析语句尾部行数上限。LIMIT n OFFSET m 取 n，LIMIT offset, count 取 count；无则 ok=false。
func ParseSQLTailLimit(raw string) (n int, ok bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, false
	}
	body := strings.TrimSpace(strings.TrimSuffix(s, ";"))
	return parsePositiveTailLimit(body)
}

// MissingPATSelectLimit 返回第一条缺少语句末尾 LIMIT 的 SELECT/WITH 下标。SHOW/EXPLAIN/DESC 不要求。
// 只认末尾的 LIMIT n、LIMIT n OFFSET m、LIMIT offset, count；子查询里的 LIMIT 不算。行数必须是正整数。
func MissingPATSelectLimit(stmts []string) (idx int, missing bool) {
	for i, stmt := range stmts {
		body := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(stmt), ";"))
		switch firstSQLKeyword(body) {
		case "SELECT", "WITH":
		default:
			continue
		}
		if _, ok := parsePositiveTailLimit(body); !ok {
			return i, true
		}
	}
	return 0, false
}

// PATSelectLimitMessage 是拒绝 PAT 查询时返回给调用方的说明。多条语句时写明第几条。
func PATSelectLimitMessage(idx, total int) string {
	if total > 1 {
		return fmt.Sprintf("第 %d 条 SQL：%s", idx+1, patSelectLimitHint)
	}
	return patSelectLimitHint
}

// PATNonZeroOffset 返回第一条用非零偏移翻页的 SELECT/WITH。LIMIT n 和 LIMIT n OFFSET 0 放行。
func PATNonZeroOffset(stmts []string) (idx int, bad bool) {
	for i, stmt := range stmts {
		body := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(stmt), ";"))
		switch firstSQLKeyword(body) {
		case "SELECT", "WITH":
		default:
			continue
		}
		if off, ok := parseTailOffset(body); ok && off > 0 {
			return i, true
		}
	}
	return 0, false
}

func PATOffsetMessage(idx, total int) string {
	if total > 1 {
		return fmt.Sprintf("第 %d 条 SQL：%s", idx+1, patOffsetHint)
	}
	return patOffsetHint
}

func parseTailOffset(body string) (n int, ok bool) {
	if m := reTailLimitOffset.FindStringSubmatch(body); m != nil {
		n, _ = strconv.Atoi(m[2])
		return n, true
	}
	if m := reTailLimitComma.FindStringSubmatch(body); m != nil {
		n, _ = strconv.Atoi(m[1])
		return n, true
	}
	if reTailLimitNum.MatchString(body) {
		return 0, true
	}
	return 0, false
}

// parsePositiveTailLimit 解析语句末尾的行数上限。LIMIT n OFFSET m 取 n，LIMIT offset, count 取 count。
func parsePositiveTailLimit(body string) (n int, ok bool) {
	if m := reTailLimitOffset.FindStringSubmatch(body); m != nil {
		n, _ = strconv.Atoi(m[1])
		return n, n > 0
	}
	if m := reTailLimitComma.FindStringSubmatch(body); m != nil {
		n, _ = strconv.Atoi(m[2])
		return n, n > 0
	}
	if m := reTailLimitNum.FindStringSubmatch(body); m != nil {
		n, _ = strconv.Atoi(m[1])
		return n, n > 0
	}
	return 0, false
}

func clampTailLimit(n, defaultN, maxN int) int {
	if n <= 0 {
		n = defaultN
	}
	if n > maxN {
		n = maxN
	}
	return n
}

// RequireExportSQLLimit 导出 SQL 必须自带 LIMIT；返回钳制后的扫描上限（代码硬顶 100 万）。
func RequireExportSQLLimit(raw string) (limit int, err error) {
	n, ok := ParseSQLTailLimit(raw)
	if !ok {
		return 0, fmt.Errorf("导出 SQL 必须包含 LIMIT")
	}
	if n > exportLimitSanityMax {
		n = exportLimitSanityMax
	}
	return n, nil
}

func ensureSelectLimit(raw string, defaultN, maxN, sanityMax int) EnsureQueryLimitResult {
	if sanityMax <= 0 {
		sanityMax = 100000
	}
	if maxN > sanityMax {
		maxN = sanityMax
	}
	if defaultN > maxN {
		defaultN = maxN
	}
	out := EnsureQueryLimitResult{DefaultLimit: defaultN, MaxLimit: maxN, AppliedLimit: defaultN}
	s := strings.TrimSpace(raw)
	if s == "" {
		out.SQL = s
		return out
	}
	semi := strings.HasSuffix(s, ";")
	body := strings.TrimSpace(strings.TrimSuffix(s, ";"))
	kw := firstSQLKeyword(body)
	switch kw {
	case "SELECT", "WITH":
	default:
		out.SQL = s
		out.AppliedLimit = maxN
		return out
	}
	if m := reTailLimitOffset.FindStringSubmatch(body); m != nil {
		n, _ := strconv.Atoi(m[1])
		off, _ := strconv.Atoi(m[2])
		n = clampTailLimit(n, defaultN, maxN)
		body = strings.TrimSpace(reTailLimitOffset.ReplaceAllString(body, ""))
		body = fmt.Sprintf("%s limit %d offset %d", body, n, off)
		out.AppliedLimit = n
	} else if m := reTailLimitComma.FindStringSubmatch(body); m != nil {
		off, _ := strconv.Atoi(m[1])
		n, _ := strconv.Atoi(m[2])
		n = clampTailLimit(n, defaultN, maxN)
		body = strings.TrimSpace(reTailLimitComma.ReplaceAllString(body, ""))
		body = fmt.Sprintf("%s limit %d, %d", body, off, n)
		out.AppliedLimit = n
	} else if m := reTailLimitNum.FindStringSubmatch(body); m != nil {
		n, _ := strconv.Atoi(m[1])
		n = clampTailLimit(n, defaultN, maxN)
		body = strings.TrimSpace(reTailLimitNum.ReplaceAllString(body, ""))
		body = fmt.Sprintf("%s limit %d", body, n)
		out.AppliedLimit = n
	} else {
		body = fmt.Sprintf("%s limit %d", body, defaultN)
		out.AppliedLimit = defaultN
	}
	if semi {
		body += ";"
	}
	out.SQL = body
	return out
}

// SplitReadOnlyStatements 拆分只读多语句，最多 maxN 条（≤0 视为 1）。
// 任一条非只读则返回错误。
func SplitReadOnlyStatements(raw string, maxN int) ([]string, error) {
	if maxN <= 0 {
		maxN = 1
	}
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, fmt.Errorf("SQL 不能为空")
	}
	parts := splitSQLStatements(s)
	kept := make([]string, 0, len(parts))
	for _, p := range parts {
		if sqlIsCommentOnly(p) {
			continue
		}
		kept = append(kept, p)
	}
	parts = kept
	if len(parts) == 0 {
		return nil, fmt.Errorf("SQL 不能为空")
	}
	if len(parts) > maxN {
		return nil, fmt.Errorf("单次最多执行 %d 条 SQL", maxN)
	}
	for _, p := range parts {
		if err := IsReadOnlySQL(p); err != nil {
			return nil, err
		}
	}
	return parts, nil
}

func splitSQLStatements(s string) []string {
	var out []string
	var b strings.Builder
	inSingle, inDouble := false, false
	flush := func() {
		part := strings.TrimSpace(b.String())
		b.Reset()
		if part != "" {
			out = append(out, part)
		}
	}
	for i := 0; i < len(s); i++ {
		if !inSingle && !inDouble {
			if strings.HasPrefix(s[i:], "--") {
				nl := strings.IndexByte(s[i:], '\n')
				if nl < 0 {
					b.WriteString(s[i:])
					break
				}
				b.WriteString(s[i : i+nl+1])
				i += nl
				continue
			}
			if s[i] == '#' && (i+1 >= len(s) || s[i+1] != '>') {
				nl := strings.IndexByte(s[i:], '\n')
				if nl < 0 {
					b.WriteString(s[i:])
					break
				}
				b.WriteString(s[i : i+nl+1])
				i += nl
				continue
			}
			if strings.HasPrefix(s[i:], "/*") {
				end := strings.Index(s[i+2:], "*/")
				if end < 0 {
					b.WriteString(s[i:])
					break
				}
				n := i + 2 + end + 2
				b.WriteString(s[i:n])
				i = n - 1
				continue
			}
		}
		c := s[i]
		if c == '\'' && !inDouble {
			inSingle = !inSingle
			b.WriteByte(c)
			continue
		}
		if c == '"' && !inSingle {
			inDouble = !inDouble
			b.WriteByte(c)
			continue
		}
		if c == ';' && !inSingle && !inDouble {
			flush()
			continue
		}
		b.WriteByte(c)
	}
	flush()
	return out
}
