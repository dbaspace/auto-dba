package ddlmatch

import (
	"auto-dba/internal/sqlcheck"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Compare complete tokens. Only fold known keywords, never identifiers or values.
var lex = regexp.MustCompile("^(?:[ \\t\\r\\n]+|--[ \\t][^\\r\\n]*|/\\*(?s:.*?)\\*/|'(?:''|[^'\\\\])*'|\"(?:\"\"|[^\"\\\\])*\"|`(?:``|[^`\\\\])*`|[a-zA-Z_0-9\\x{80}-\\x{10ffff}]+|[(),.;]|[-+*/:<>=!%&|~^?]+)")

const keywords = " ALTER TABLE ADD COLUMN IF NOT EXISTS DEFAULT NULL CREATE UNIQUE INDEX ON DROP RENAME TO COMMENT IS CONSTRAINT PRIMARY KEY REFERENCES CASCADE DELETE SET TYPE MODIFY CHANGE VARCHAR INT INTEGER BIGINT BOOLEAN TEXT TRUE FALSE TIMESTAMP WITH WITHOUT TIME ZONE "

type Part struct {
	SQL  string `json:"sql"`
	Key  string `json:"-"`
	Ord  int    `json:"ord"`
	Used bool   `json:"used"`
	// Use the original comparison key, but omit this source's SQL from reports.
	SummaryOnly bool `json:"-"`
}

func Proof(raw string) ([]Part, error) {
	var out []Part
	var tokens []string
	start := 0
	for i := 0; i < len(raw); {
		s := lex.FindString(raw[i:])
		line := strings.HasPrefix(s, "-- ") || strings.HasPrefix(s, "--\t")
		block := strings.HasPrefix(s, "/*") && strings.HasSuffix(s, "*/")
		quoted := s != "" && (s[0] == 39 || s[0] == 34 || s[0] == 96)
		if s == "" || strings.ContainsRune(s, 0) || block && (strings.HasPrefix(s, "/*!") || strings.HasPrefix(s, "/*+") || strings.HasPrefix(s, "/*M!") || strings.Contains(s[2:], "/*")) ||
			!quoted && !line && !block && (strings.Contains(s, "--") || strings.Contains(s, "/*")) {
			return nil, errors.New("SQL 含无法安全比对的引号、注释或语法，请拆分后重新测试")
		}
		i += len(s)
		if s == ";" {
			if len(tokens) > 0 {
				out = append(out, Part{SQL: strings.TrimSpace(raw[start:i]), Key: strings.Join(tokens, "\x00"), Ord: len(out) + 1})
				tokens = nil
			}
			start = i
		} else if !line && !block && strings.Trim(s, " \r\n\t") != "" {
			if u := strings.ToUpper(s); !quoted && len(u) == len(s) && strings.Contains(keywords, " "+u+" ") {
				s = u
			}
			tokens = append(tokens, s)
		}
	}
	if len(tokens) > 0 {
		out = append(out, Part{SQL: strings.TrimSpace(raw[start:]), Key: strings.Join(tokens, "\x00"), Ord: len(out) + 1})
	}
	if len(out) == 0 || len(out) != len(sqlcheck.SplitSQL(raw)) {
		return nil, errors.New("无法确认 SQL 语句边界，请按分号分隔完整语句")
	}
	return out, nil
}

type Source struct {
	ID    string
	Parts []Part
}
type Hit struct {
	Test int
	Prod int
}

func Cover(sources []Source, sql string) (map[string][]Hit, error) {
	prod, err := Proof(sql)
	if err != nil {
		return nil, err
	}
	hits := map[string][]Hit{}
	n := 0
	skipped := map[string]bool{}
	for _, src := range sources {
		for _, p := range src.Parts {
			if p.Used || n == len(prod) {
				continue
			}
			if p.Key != prod[n].Key {
				for _, s := range Parse(p.SQL) {
					if s.Table != "" {
						skipped[strings.ToLower(s.Table)] = true
					}
				}
				continue
			}
			for _, s := range Parse(p.SQL) {
				if skipped[strings.ToLower(s.Table)] {
					return nil, fmt.Errorf("第 %d 条语句跳过同表前置变更，请按测试顺序提交", n+1)
				}
			}
			hits[src.ID] = append(hits[src.ID], Hit{p.Ord, n + 1})
			n++
		}
	}
	if n < len(prod) {
		return nil, fmt.Errorf("生产第 %d 条 SQL 未被可发布的测试语句按顺序覆盖，请检查内容、次数和顺序", n+1)
	}
	for _, s := range sources {
		if len(hits[s.ID]) == 0 {
			return nil, errors.New("存在未匹配的测试工单，请移除无关工单")
		}
	}
	return hits, nil
}
