package colmask

import (
	"encoding/json"
	"strings"
)

const patSensitiveHint = "PAT 查询可能带出敏感列明文"

// PATSensitiveBlocked 在已配置脱敏列时，拒绝 PAT 里可能把这些列以明文带出的 SELECT/WITH。
// 别名、表达式、SELECT * 和无法解析的选择列表都拒绝。其它语句不在这里判断。
func PATSensitiveBlocked(stmts, columns []string) (idx int, msg string, blocked bool) {
	want := maskNameSet(columns)
	if len(want) == 0 {
		return 0, "", false
	}
	for i, stmt := range stmts {
		if patSensitiveStmt(stmt, want) {
			return i, patSensitiveHint, true
		}
	}
	return 0, "", false
}

func patSensitiveStmt(stmt string, want map[string]struct{}) bool {
	body := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(stmt), ";"))
	switch strings.ToUpper(firstWord(body)) {
	case "SELECT", "WITH":
	default:
		return false
	}
	items, ok := parseOuterSelectItems(body)
	if !ok {
		return true
	}
	for _, it := range items {
		switch it.kind {
		case "star", "expr":
			return true
		case "col":
			if _, hit := want[it.name]; hit {
				return true
			}
		}
	}
	return false
}

func firstWord(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	for i, r := range s {
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '(' {
			return s[:i]
		}
	}
	return s
}

func maskNameSet(columns []string) map[string]struct{} {
	want := map[string]struct{}{}
	for _, c := range columns {
		c = strings.ToLower(strings.TrimSpace(c))
		if c != "" {
			want[c] = struct{}{}
		}
	}
	return want
}

// TopicCarriesSensitiveName 用脱敏列名判断 topic 是否敏感。命中时 PAT 不返回消息正文。
func TopicCarriesSensitiveName(topic string, columns []string) bool {
	want := maskNameSet(columns)
	if len(want) == 0 {
		return false
	}
	topic = strings.ToLower(strings.TrimSpace(topic))
	if _, ok := want[topic]; ok {
		return true
	}
	for _, part := range strings.FieldsFunc(topic, func(r rune) bool {
		return r == '.' || r == '_' || r == '-'
	}) {
		if _, ok := want[part]; ok {
			return true
		}
	}
	return false
}

// MaskJSONText 把 JSON 对象里命中脱敏列的值改成 ***。不是 JSON 对象时原样返回。
func MaskJSONText(raw string, columns []string) string {
	want := maskNameSet(columns)
	raw = strings.TrimSpace(raw)
	if raw == "" || len(want) == 0 || (raw[0] != '{' && raw[0] != '[') {
		return raw
	}
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		return raw
	}
	if !maskJSONValue(v, want) {
		return raw
	}
	b, err := json.Marshal(v)
	if err != nil {
		return raw
	}
	return string(b)
}

func maskJSONValue(v any, want map[string]struct{}) bool {
	changed := false
	switch val := v.(type) {
	case map[string]any:
		for k, child := range val {
			if _, ok := want[strings.ToLower(k)]; ok {
				val[k] = "***"
				changed = true
				continue
			}
			if maskJSONValue(child, want) {
				changed = true
			}
		}
	case []any:
		for _, child := range val {
			if maskJSONValue(child, want) {
				changed = true
			}
		}
	}
	return changed
}

// MaskTabular 按列名打码二维结果。列名命中时该格改成 ***，字符串格子里的 JSON 同样打码。
func MaskTabular(names []string, rows [][]any, columns []string) {
	want := maskNameSet(columns)
	if len(want) == 0 {
		return
	}
	hit := map[int]struct{}{}
	for i, name := range names {
		if _, ok := want[strings.ToLower(strings.TrimSpace(name))]; ok {
			hit[i] = struct{}{}
		}
	}
	for r := range rows {
		for c := range rows[r] {
			if _, ok := hit[c]; ok {
				if rows[r][c] != nil {
					rows[r][c] = "***"
				}
				continue
			}
			text, ok := rows[r][c].(string)
			if !ok {
				continue
			}
			rows[r][c] = MaskJSONText(text, columns)
		}
	}
}
