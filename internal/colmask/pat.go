package colmask

import (
	"encoding/json"
	"strings"
)

// SensitiveColumnMessage 写明命中的脱敏列，供 PAT 和 CLI 直接展示。
func SensitiveColumnMessage(names []string) string {
	return "触发敏感数据脱敏：" + strings.Join(names, "、")
}

// HitMaskColumns 按结果列名对照脱敏配置，返回配置里的写法。大小写不敏感，同名只保留一次。
func HitMaskColumns(names, columns []string) []string {
	display := maskDisplay(columns)
	if len(display) == 0 {
		return nil
	}
	var out []string
	seen := map[string]struct{}{}
	for _, name := range names {
		key := strings.ToLower(strings.TrimSpace(name))
		show, ok := display[key]
		if !ok {
			continue
		}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, show)
	}
	return out
}

// PATSensitiveBlocked 在已写明的列名或表达式命中脱敏配置时拒绝。星号不在这里拒绝，交给探测拿结果列名。
// 只看最外层选择列表。WHERE、JOIN 和子查询里的列名不在这里判断。只包一层已列明列的派生表星号可以放过。
func PATSensitiveBlocked(stmts, columns []string) (idx int, msg string, blocked bool) {
	display := maskDisplay(columns)
	if len(display) == 0 {
		return 0, "", false
	}
	for i, stmt := range stmts {
		hits, _ := patInspect(stmt, display)
		if len(hits) > 0 {
			return i, SensitiveColumnMessage(hits), true
		}
	}
	return 0, "", false
}

// PATNeedsColumnProbe 选择列表仍有星号或无法解析时，需要先执行一次以读取结果列名。
func PATNeedsColumnProbe(stmts []string) (idx int, need bool) {
	for i, stmt := range stmts {
		_, star := patInspect(stmt, nil)
		if star {
			return i, true
		}
	}
	return 0, false
}

func patInspect(stmt string, display map[string]string) (hits []string, star bool) {
	body := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(stmt), ";"))
	if inner, ok := derivedStarInner(body); ok {
		body = strings.TrimSpace(inner)
	}
	switch strings.ToUpper(firstWord(body)) {
	case "SELECT", "WITH":
	default:
		return nil, false
	}
	seen := map[string]struct{}{}
	add := func(show string) {
		key := strings.ToLower(strings.TrimSpace(show))
		if key == "" {
			return
		}
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		hits = append(hits, strings.TrimSpace(show))
	}
	list, ok := outerSelectList(body)
	if !ok {
		return nil, true
	}
	parts := splitSelectList(list)
	if len(parts) == 0 {
		return nil, true
	}
	for _, part := range parts {
		it := classifySelectItem(part)
		switch it.kind {
		case "star":
			star = true
		case "col":
			if show, ok := display[it.name]; ok {
				add(show)
			}
		default:
			for _, show := range exprMaskNames(stripSelectAlias(part), display) {
				add(show)
			}
		}
	}
	return hits, star
}

func exprMaskNames(expr string, display map[string]string) []string {
	if len(display) == 0 {
		return nil
	}
	var out []string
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
			if show, ok := display[name]; ok {
				out = append(out, show)
			}
			i = end
			continue
		}
		i++
	}
	return out
}

func maskDisplay(columns []string) map[string]string {
	out := map[string]string{}
	for _, c := range columns {
		raw := strings.TrimSpace(c)
		key := strings.ToLower(raw)
		if key == "" {
			continue
		}
		if _, ok := out[key]; ok {
			continue
		}
		out[key] = raw
	}
	return out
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
