package dbprobe

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
)

const (
	patShowDeniedHint    = "PAT 查询不允许该 SHOW 语句"
	patShowStarRocksHint = "仅 StarRocks 可以执行该 SHOW"
	patSecretReadHint    = "PAT 查询不允许读取账号、口令或服务器文件"
	patMetaTableHint     = "PAT 查询不允许读取平台登记信息"
)

var (
	rePATSecretRead = regexp.MustCompile(`(?i)(^|[^a-z0-9_])(pg_authid|pg_shadow|pg_read_file|pg_read_binary_file|lo_import|lo_export|dblink_exec|dblink|load_file)([^a-z0-9_]|$)`)
	rePATMySQLUser  = regexp.MustCompile(`(?i)(^|[^a-z0-9_])mysql\s*\.\s*user([^a-z0-9_]|$)`)
	rePATMetaTable  = regexp.MustCompile(`(?i)(^|[^a-z0-9_])(tbl_users|tbl_instances|tbl_db_accounts|tbl_client_pats|tbl_global_args|tbl_nacos_admin|tbl_oss_settings)([^a-z0-9_]|$)`)
	rePATShowWrite  = regexp.MustCompile(`(?i)(^|[^a-z0-9_])(into|outfile|dumpfile)([^a-z0-9_]|$)`)
	rePATExport     = regexp.MustCompile(`(?i)(^|[^a-z0-9_])(copy|outfile|dumpfile|lo_export|lo_import|export)([^a-z0-9_]|$)`)
	rePATExportTo   = regexp.MustCompile(`(?i)(^|[^a-z0-9_])to[[:space:]]+(stdout|program)([^a-z0-9_]|$)`)
	rePATIntoFiles  = regexp.MustCompile(`(?i)(^|[^a-z0-9_])into[[:space:]]+files([^a-z0-9_]|$)`)
)

const patExportHint = "PAT 查询不允许把结果导出到文件"

type patShowClass int

const (
	patShowDeny patShowClass = iota
	patShowAny
	patShowStarRocks
)

// PATQueryBlocked 返回第一条 PAT 不能执行的语句。浏览器查询不调用。
func PATQueryBlocked(stmts []string) (idx int, msg string, blocked bool) {
	for i, stmt := range stmts {
		if reason := patQueryBlockReason(stmt); reason != "" {
			if len(stmts) > 1 {
				reason = fmt.Sprintf("第 %d 条 SQL：%s", i+1, reason)
			}
			return i, reason, true
		}
	}
	return 0, "", false
}

// PATStarRocksShowOnly 在已经知道目标库引擎后调用。StarRocks 专有 SHOW 落到其它引擎时拒绝。
func PATStarRocksShowOnly(stmts []string, dbType string) (idx int, msg string, blocked bool) {
	if normType(dbType) == "starrocks" {
		return 0, "", false
	}
	for i, stmt := range stmts {
		if classifyPATShow(stmt) != patShowStarRocks {
			continue
		}
		reason := patShowStarRocksHint
		if len(stmts) > 1 {
			reason = fmt.Sprintf("第 %d 条 SQL：%s", i+1, reason)
		}
		return i, reason, true
	}
	return 0, "", false
}

func patQueryBlockReason(stmt string) string {
	body := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(stmt), ";"))
	if body == "" {
		return ""
	}
	scanned := stripIdentQuotes(maskSQLCommentsAndStrings(body))
	if rePATMetaTable.MatchString(scanned) {
		return patMetaTableHint
	}
	if rePATSecretRead.MatchString(scanned) || rePATMySQLUser.MatchString(scanned) {
		return patSecretReadHint
	}
	if rePATExport.MatchString(scanned) || rePATExportTo.MatchString(scanned) || rePATIntoFiles.MatchString(scanned) {
		return patExportHint
	}
	switch classifyPATShow(body) {
	case patShowDeny:
		if firstSQLKeyword(body) == "SHOW" {
			return patShowDeniedHint
		}
	case patShowAny, patShowStarRocks:
		if rePATShowWrite.MatchString(scanned) {
			return patShowDeniedHint
		}
	}
	return ""
}

func isAdminShow(sql string) bool {
	fields := strings.Fields(stripIdentQuotes(maskSQLCommentsAndStrings(sql)))
	return len(fields) >= 2 && strings.EqualFold(fields[0], "ADMIN") && strings.EqualFold(fields[1], "SHOW")
}

func classifyPATShow(stmt string) patShowClass {
	body := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(stmt), ";"))
	scanned := stripIdentQuotes(maskSQLCommentsAndStrings(body))
	fields := strings.Fields(scanned)
	if isAdminShow(body) {
		return patShowStarRocks
	}
	if len(fields) < 2 || !strings.EqualFold(fields[0], "SHOW") {
		return patShowDeny
	}
	i := 1
	if strings.EqualFold(fields[i], "FULL") {
		i++
		if i >= len(fields) {
			return patShowDeny
		}
	}
	rest := fields[i:]
	if hasShowPrefix(rest, "CREATE", "USER") ||
		hasShowPrefix(rest, "CREATE", "STORAGE", "VOLUME") ||
		hasShowPrefix(rest, "GRANTS") ||
		hasShowPrefix(rest, "USERS") ||
		hasShowPrefix(rest, "ROLES") ||
		hasShowPrefix(rest, "PROPERTY") ||
		hasShowPrefix(rest, "AUTHENTICATION") ||
		hasShowPrefix(rest, "REPOSITORIES") ||
		hasShowPrefix(rest, "STORAGE", "VOLUMES") ||
		hasShowPrefix(rest, "STORAGE", "VOLUME") ||
		hasShowPrefix(rest, "WHITELIST") ||
		hasShowPrefix(rest, "SQLBLACKLIST") {
		return patShowDeny
	}
	if hasShowPrefix(rest, "DATABASES") || hasShowPrefix(rest, "SCHEMAS") {
		return patShowDeny
	}
	if hasShowPrefix(rest, "TABLES") ||
		hasShowPrefix(rest, "COLUMNS") ||
		hasShowPrefix(rest, "FIELDS") ||
		hasShowPrefix(rest, "INDEX") ||
		hasShowPrefix(rest, "INDEXES") ||
		hasShowPrefix(rest, "KEYS") ||
		hasShowPrefix(rest, "CREATE", "TABLE") ||
		hasShowPrefix(rest, "CREATE", "VIEW") {
		return patShowAny
	}
	return patShowStarRocks
}

const patForeignDBHint = "PAT 查询不允许访问其他数据库"

// PATForeignDatabase 拒绝 MySQL 系和 ClickHouse 上指向其他库的表名。PostgreSQL 的 schema.table 不在此列。
func PATForeignDatabase(stmts []string, dbType, currentDB string) (idx int, msg string, blocked bool) {
	if !CrossDBEngine(dbType) {
		return 0, "", false
	}
	current := strings.ToLower(strings.TrimSpace(currentDB))
	for i, stmt := range stmts {
		if name := deniedDatabase(sqlWords(stmt), func(name string) bool { return patDBNameAllowed(name, current) }); name != "" {
			reason := patForeignDBHint + " " + name
			if len(stmts) > 1 {
				reason = fmt.Sprintf("第 %d 条 SQL：%s", i+1, reason)
			}
			return i, reason, true
		}
	}
	return 0, "", false
}

func CrossDBEngine(dbType string) bool {
	switch family(dbType) {
	case "mysql", "clickhouse":
		return true
	default:
		return false
	}
}

func patDBNameAllowed(name, current string) bool {
	n := strings.ToLower(strings.TrimSpace(name))
	if n == "" {
		return true
	}
	if n == "information_schema" {
		return true
	}
	return current != "" && n == current
}

// BrowserDatabasesAllowed 检查普通查询中明确引用的库，允许同实例已授权库。
// PG 的 schema 与数据库不同，不作为跨库引用处理。
func BrowserDatabasesAllowed(stmts []string, dbType string, allowed func(string) bool) bool {
	if !CrossDBEngine(dbType) {
		return true
	}
	for _, stmt := range stmts {
		if deniedDatabase(splitSQLWords(stmt, true), allowed) != "" {
			return false
		}
	}
	return true
}

func deniedDatabase(words []string, allowed func(string) bool) string {
	for i := 0; i < len(words); i++ {
		w := strings.ToLower(words[i])
		if w == "show" {
			if name := foreignInShow(words, i, allowed); name != "" {
				return name
			}
			continue
		}
		if w == "from" || w == "join" {
			if name := foreignInTableList(words, &i, allowed); name != "" {
				return name
			}
		}
	}
	return ""
}

func foreignInShow(words []string, showAt int, allowed func(string) bool) string {
	k := showAt + 1
	if k < len(words) && strings.EqualFold(words[k], "full") {
		k++
	}
	kind := ""
	if k < len(words) {
		kind = strings.ToLower(words[k])
	}
	if kind == "create" {
		for j := k; j < len(words) && j < showAt+8; j++ {
			lw := strings.ToLower(words[j])
			if lw != "table" && lw != "view" {
				continue
			}
			qual, _, _ := readDotted(words, j+1)
			if qual != "" && !allowed(qual) {
				return qual
			}
			return ""
		}
	}
	froms := 0
	for j := showAt + 1; j < len(words); j++ {
		lw := strings.ToLower(words[j])
		if lw == "where" || lw == "limit" || lw == "like" || lw == "order" || lw == "union" {
			break
		}
		if lw != "from" {
			continue
		}
		froms++
		qual, parts, _ := readDotted(words, j+1)
		if qual != "" && !allowed(qual) {
			return qual
		}
		if (kind == "tables" || kind == "open" || froms >= 2) && qual == "" && parts == 1 {
			name := words[j+1]
			if !allowed(name) {
				return name
			}
		}
	}
	return ""
}

func foreignInTableList(words []string, i *int, allowed func(string) bool) string {
	j := *i + 1
	for j < len(words) {
		if words[j] == "," {
			j++
			continue
		}
		if isTableListEnd(words[j]) {
			*i = j - 1
			return ""
		}
		qual, parts, next := readDotted(words, j)
		if parts == 0 {
			*i = j
			return ""
		}
		if qual != "" && !allowed(qual) {
			*i = next
			return qual
		}
		j = skipAlias(words, next)
		if j < len(words) && words[j] == "," {
			continue
		}
		*i = j - 1
		return ""
	}
	*i = len(words) - 1
	return ""
}

func readDotted(words []string, i int) (qual string, parts int, next int) {
	if i >= len(words) || words[i] == "." {
		return "", 0, i
	}
	first := words[i]
	parts = 1
	j := i + 1
	if j+1 < len(words) && words[j] == "." && words[j+1] != "." {
		qual = first
		parts = 2
		j += 2
		if j+1 < len(words) && words[j] == "." && words[j+1] != "." {
			parts = 3
			j += 2
		}
	}
	return qual, parts, j
}

func skipAlias(words []string, i int) int {
	if i < len(words) && strings.EqualFold(words[i], "as") {
		i++
	}
	if i < len(words) && words[i] != "." && words[i] != "," && !isTableListEnd(words[i]) {
		i++
	}
	return i
}

func isTableListEnd(w string) bool {
	switch strings.ToLower(w) {
	case "where", "on", "using", "group", "order", "limit", "union", "having", "window", "set",
		"left", "right", "inner", "outer", "full", "cross", "join", "straight_join", "natural",
		"select", "with", "into", "for", "offset":
		return true
	default:
		return false
	}
}

func sqlWords(s string) []string { return splitSQLWords(s, false) }

func splitSQLWords(s string, keepComma bool) []string {
	s = stripIdentQuotes(maskSQLCommentsAndStrings(s))
	var out []string
	var b strings.Builder
	flush := func() {
		if b.Len() == 0 {
			return
		}
		out = append(out, b.String())
		b.Reset()
	}
	for _, r := range s {
		switch {
		case r == '.' || (keepComma && r == ','):
			flush()
			out = append(out, string(r))
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '$':
			b.WriteRune(r)
		default:
			flush()
		}
	}
	flush()
	return out
}

func hasShowPrefix(fields []string, prefix ...string) bool {
	if len(fields) < len(prefix) {
		return false
	}
	for i, word := range prefix {
		if !strings.EqualFold(fields[i], word) {
			return false
		}
	}
	return true
}

func stripIdentQuotes(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '`' || r == '"' {
			return ' '
		}
		return r
	}, s)
}

// maskSQLCommentsAndStrings 去掉注释、单引号字符串和 dollar-quote，保留双引号与反引号里的标识符。
func maskSQLCommentsAndStrings(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		if strings.HasPrefix(s[i:], "--") {
			if nl := strings.IndexByte(s[i:], '\n'); nl >= 0 {
				i += nl + 1
			} else {
				i = len(s)
			}
			b.WriteByte(' ')
			continue
		}
		if strings.HasPrefix(s[i:], "/*") {
			if end := strings.Index(s[i+2:], "*/"); end >= 0 {
				i += 2 + end + 2
			} else {
				i = len(s)
			}
			b.WriteByte(' ')
			continue
		}
		if s[i] == '\'' {
			i++
			for i < len(s) {
				if s[i] == '\'' {
					if i+1 < len(s) && s[i+1] == '\'' {
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
			b.WriteByte(' ')
			continue
		}
		if s[i] == '$' {
			j := i + 1
			for j < len(s) && (s[j] == '_' || unicode.IsLetter(rune(s[j])) || unicode.IsDigit(rune(s[j]))) {
				j++
			}
			if j < len(s) && s[j] == '$' {
				tag := s[i : j+1]
				i = j + 1
				if k := strings.Index(s[i:], tag); k >= 0 {
					i += k + len(tag)
				} else {
					i = len(s)
				}
				b.WriteByte(' ')
				continue
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}
