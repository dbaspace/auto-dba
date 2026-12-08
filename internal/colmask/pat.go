package colmask

import (
	"encoding/json"
	"strings"
)

const patSensitiveHint = "PAT 查询可能带出敏感列明文"

// PATSensitiveBlocked 在已配置脱敏列时，拒绝 PAT 里可能把这些列以明文带出的 SELECT/WITH。
// 直接从基表写出的星号、无法解析的选择列表，以及列名或表达式里出现脱敏列，都会拒绝。
// 不引用这些列的函数、计算，以及只包一层已列明列的派生表的星号，可以执行。其它语句不在这里判断。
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
	if inner, ok := derivedStarInner(body); ok {
		body = strings.TrimSpace(inner)
	}
	switch strings.ToUpper(firstWord(body)) {
	case "SELECT", "WITH":
	default:
		return false
	}
	return patSelectListBlocked(body, want)
}

// patSelectListBlocked 只看最外层选择列表。WHERE、JOIN 和子查询里的列名不在这里判断。
func patSelectListBlocked(sql string, want map[string]struct{}) bool {
	list, ok := outerSelectList(sql)
	if !ok {
		return true
	}
	parts := splitSelectList(list)
	if len(parts) == 0 {
		return true
	}
	for _, part := range parts {
		it := classifySelectItem(part)
		switch it.kind {
		case "star":
			return true
		case "col":
			if _, hit := want[it.name]; hit {
				return true
			}
		default:
			if exprHitsMask(stripSelectAlias(part), want) {
				return true
			}
		}
	}
	return false
}

// derivedStarInner 只看穿一层 `SELECT * FROM (子查询) 别名`。基表星号、t.* 和联表不看穿。
func derivedStarInner(sql string) (string, bool) {
	list, ok := outerSelectList(sql)
	if !ok || strings.TrimSpace(list) != "*" {
		return "", false
	}
	rest, ok := afterOuterFrom(sql)
	if !ok {
		return "", false
	}
	rest = strings.TrimSpace(rest)
	if rest == "" || rest[0] != '(' {
		return "", false
	}
	inner, tail, ok := splitBalancedParen(rest)
	if !ok {
		return "", false
	}
	tail = skipDerivedAlias(tail)
	if !singleDerivedTail(tail) {
		return "", false
	}
	inner = strings.TrimSpace(inner)
	if inner == "" {
		return "", false
	}
	return inner, true
}

func afterOuterFrom(sql string) (string, bool) {
	s := sql
	n := len(s)
	depth := 0
	for i := 0; i < n; {
		i = skipSQLGap(s, i)
		if i >= n {
			break
		}
		if s[i] == '\'' || s[i] == '"' || s[i] == '`' {
			i = skipSQLQuote(s, i)
			continue
		}
		if s[i] == '(' {
			depth++
			i++
			continue
		}
		if s[i] == ')' {
			if depth > 0 {
				depth--
			}
			i++
			continue
		}
		if depth == 0 && matchSQLWord(s, i, "from") {
			return s[i+len("from"):], true
		}
		i++
	}
	return "", false
}

func splitBalancedParen(s string) (inner, rest string, ok bool) {
	if s == "" || s[0] != '(' {
		return "", "", false
	}
	depth := 0
	for i := 0; i < len(s); {
		i = skipSQLGap(s, i)
		if i >= len(s) {
			break
		}
		if s[i] == '\'' || s[i] == '"' || s[i] == '`' {
			i = skipSQLQuote(s, i)
			continue
		}
		if s[i] == '(' {
			depth++
			i++
			continue
		}
		if s[i] == ')' {
			depth--
			i++
			if depth == 0 {
				return s[1 : i-1], s[i:], true
			}
			continue
		}
		i++
	}
	return "", "", false
}

func skipDerivedAlias(s string) string {
	s = strings.TrimSpace(s)
	if matchSQLWord(s, 0, "as") {
		s = strings.TrimSpace(s[len("as"):])
	}
	if s == "" || derivedTailKeyword(s) {
		return s
	}
	_, end, ok := readSQLIdent(s, 0)
	if !ok {
		return s
	}
	return strings.TrimSpace(s[end:])
}

func derivedTailKeyword(s string) bool {
	for _, word := range []string{"where", "order", "limit", "offset", "fetch", "group", "having", "join", "union", "except", "intersect", "inner", "left", "right", "cross", "full"} {
		if matchSQLWord(s, 0, word) {
			return true
		}
	}
	return false
}

func singleDerivedTail(rest string) bool {
	s := strings.TrimSpace(rest)
	depth := 0
	seenClause := false
	for i := 0; i < len(s); {
		i = skipSQLGap(s, i)
		if i >= len(s) {
			break
		}
		if s[i] == '\'' || s[i] == '"' || s[i] == '`' {
			i = skipSQLQuote(s, i)
			continue
		}
		if s[i] == '(' {
			depth++
			i++
			continue
		}
		if s[i] == ')' {
			if depth > 0 {
				depth--
			}
			i++
			continue
		}
		if depth == 0 && s[i] == ',' && !seenClause {
			return false
		}
		if depth == 0 && (matchSQLWord(s, i, "join") || matchSQLWord(s, i, "union") || matchSQLWord(s, i, "except") || matchSQLWord(s, i, "intersect")) {
			return false
		}
		if depth == 0 && (matchSQLWord(s, i, "where") || matchSQLWord(s, i, "order") || matchSQLWord(s, i, "limit") || matchSQLWord(s, i, "offset") || matchSQLWord(s, i, "fetch") || matchSQLWord(s, i, "group") || matchSQLWord(s, i, "having")) {
			seenClause = true
		}
		i++
	}
	return true
}

func exprHitsMask(expr string, want map[string]struct{}) bool {
	for i := 0; i < len(expr); {
		i = skipSQLGap(expr, i)
		if i >= len(expr) {
			break
		}
		if expr[i] == '\'' {
			i = skipSQLQuote(expr, i)
			continue
		}
		if expr[i] == '"' || expr[i] == '`' || isIdentStart(expr[i]) {
			raw, end, ok := readSQLIdent(expr, i)
			if !ok {
				i++
				continue
			}
			name := strings.ToLower(raw)
			if unquoted, ok := unquoteIdent(raw); ok {
				name = strings.ToLower(unquoted)
			}
			if _, hit := want[name]; hit {
				return true
			}
			i = end
			continue
		}
		i++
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
