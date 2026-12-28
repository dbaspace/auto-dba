package ddlmatch

import (
	"auto-dba/internal/sqlcheck"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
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
	return ProofForEngine("", raw)
}

// A comparison key is not a SQL validator. Recognize empty dimensions only
// at unambiguous PostgreSQL type positions, never in array expressions.
func arrayType(tokens []string) bool {
	n := len(tokens)
	if n == 0 {
		return false
	}
	if tokens[n-1] == "[]" {
		return true
	}
	switch strings.ToUpper(tokens[n-1]) {
	case "INTEGER", "INT", "INT2", "INT4", "INT8", "BIGINT", "SMALLINT", "TEXT", "BOOLEAN", "BOOL", "UUID", "VARCHAR", "JSONB", "NUMERIC", "DATE", "TIMESTAMP":
	default:
		return false
	}
	if n >= 2 && (tokens[n-2] == "::" || tokens[n-2] == "TYPE" || strings.EqualFold(tokens[n-2], "AS")) {
		return true
	}
	if n < 3 {
		return false
	}
	switch tokens[n-3] {
	case "COLUMN", "ADD", "EXISTS":
		return tokens[0] == "ALTER"
	case "(", ",":
		return tokens[0] == "CREATE" && tokens[1] == "TABLE"
	}
	return false
}

func comparisonError(raw string, offset, ord int, reason string) error {
	prefix := raw[:offset]
	return fmt.Errorf("第 %d 条语句（第 %d 行，第 %d 列）%s", ord, 1+strings.Count(prefix, "\n"), 1+utf8.RuneCountInString(prefix[strings.LastIndexByte(prefix, '\n')+1:]), reason)
}

// ProofForEngine keeps the original token stream for previously supported SQL.
func ProofForEngine(engine, raw string) ([]Part, error) {
	pg := strings.EqualFold(engine, "postgres") || strings.EqualFold(engine, "postgresql")
	var out []Part
	var tokens []string
	start := 0
	for i := 0; i < len(raw); {
		if pg && raw[i] == '[' {
			end := i + 1
			for end < len(raw) && strings.ContainsRune(" \t\r\n", rune(raw[end])) {
				end++
			}
			if end >= len(raw) || raw[end] != ']' || !arrayType(tokens) {
				return nil, comparisonError(raw, i, len(out)+1, "无法识别数组类型，请核对方括号、下标或切片")
			}
			tokens = append(tokens, "[]")
			i = end + 1
			continue
		}
		s := lex.FindString(raw[i:])
		line := strings.HasPrefix(s, "-- ") || strings.HasPrefix(s, "--\t")
		block := strings.HasPrefix(s, "/*") && strings.HasSuffix(s, "*/")
		quoted := s != "" && (s[0] == 39 || s[0] == 34 || s[0] == 96)
		if s == "" || strings.ContainsRune(s, 0) || block && (strings.HasPrefix(s, "/*!") || strings.HasPrefix(s, "/*+") || strings.HasPrefix(s, "/*M!") || strings.Contains(s[2:], "/*")) ||
			!quoted && !line && !block && (strings.Contains(s, "--") || strings.Contains(s, "/*")) {
			return nil, comparisonError(raw, i, len(out)+1, "含无法安全比对的引号、注释或语法，请拆分后重新测试")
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
