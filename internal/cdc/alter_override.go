package cdc

import (
	"regexp"
	"strings"
)

// SplitSQLStatements 按分号拆分多条 SQL，忽略单引号、双引号、反引号内的分号，去掉整行 -- 注释。
func SplitSQLStatements(text string) []string {
	var lines []string
	for _, ln := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(ln), "--") {
			continue
		}
		lines = append(lines, ln)
	}
	src := strings.Join(lines, "\n")
	var out []string
	var b strings.Builder
	var quote rune
	escaped := false
	flush := func() {
		if s := strings.TrimSpace(b.String()); s != "" {
			out = append(out, s)
		}
		b.Reset()
	}
	for _, r := range src {
		switch {
		case escaped:
			escaped = false
		case quote != 0 && r == '\\':
			escaped = true
		case quote != 0:
			if r == quote {
				quote = 0
			}
		case r == '\'' || r == '"' || r == '`':
			quote = r
		case r == ';':
			flush()
			continue
		}
		b.WriteRune(r)
	}
	flush()
	return out
}

var alterTableNameRe = regexp.MustCompile("(?i)^ALTER\\s+TABLE\\s+(?:`?[^`.\\s]+`?\\.)?`?([^`\\s]+)`?")
