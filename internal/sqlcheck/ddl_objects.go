package sqlcheck

import (
	"regexp"
	"strings"
)

// DDLObject 是一条 DDL 要改的已有表。Schema 为空表示用所选库。
type DDLObject struct {
	Schema string
	Table  string
}

var reRoutineLoadControl = regexp.MustCompile(`(?is)^(pause|resume|stop)\s+routine\s+load\s+for\s+\S+`)

// isRoutineLoadControl 只认 StarRocks 的 PAUSE / RESUME / STOP ROUTINE LOAD FOR。
// 任务名可以是库.任务名，也可以省略库。其它动作（如 PIPE）不是。
func isRoutineLoadControl(stmt string) bool {
	s := strings.TrimSpace(stripSQLComments(stmt))
	s = strings.TrimRight(s, "; \t\r\n")
	return reRoutineLoadControl.MatchString(s)
}

// DDLObjectsToConfirm 从多条 DDL 里取出要确认存在的表。
// CREATE TABLE 不要求已存在；同一脚本里更早建出的表，后面的语句也不算缺。
// 语句写了别的库名时，rejects 记下错误，该表不进入核对名单。
func DDLObjectsToConfirm(sql, selectedDB string) (tables []DDLObject, rejects []string) {
	selectedDB = strings.TrimSpace(selectedDB)
	created := map[string]struct{}{}
	seen := map[string]struct{}{}
	for _, stmt := range SplitSQL(sql) {
		if statementIsCreateTable(stmt) {
			if schema, table, ok := parseCreateTableName(stmt); ok {
				created[objectKey(schema, table, selectedDB)] = struct{}{}
			}
			continue
		}
		if isRoutineLoadControl(stmt) {
			continue
		}
		for _, obj := range statementObjects(stmt) {
			if obj.Table == "" {
				continue
			}
			if obj.Schema != "" && selectedDB != "" && !strings.EqualFold(obj.Schema, selectedDB) {
				rejects = append(rejects, "语句指定的库 "+obj.Schema+" 与所选库 "+selectedDB+" 不一致")
				continue
			}
			key := objectKey(obj.Schema, obj.Table, selectedDB)
			if _, ok := created[key]; ok {
				continue
			}
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			tables = append(tables, obj)
		}
	}
	return tables, rejects
}

func objectKey(schema, table, selectedDB string) string {
	if strings.TrimSpace(schema) == "" {
		schema = selectedDB
	}
	return strings.ToLower(strings.TrimSpace(schema)) + "\x00" + strings.ToLower(strings.TrimSpace(table))
}

func statementObjects(stmt string) []DDLObject {
	if schema, table, ok := parseAlterTableName(stmt); ok {
		return []DDLObject{{Schema: schema, Table: table}}
	}
	if objs, ok := parseDropTables(stmt); ok {
		return objs
	}
	if schema, table, ok := parseTruncateTable(stmt); ok {
		return []DDLObject{{Schema: schema, Table: table}}
	}
	if schema, table, ok := parseCreateRoutineLoadTable(stmt); ok {
		return []DDLObject{{Schema: schema, Table: table}}
	}
	return nil
}

func parseAlterTableName(stmt string) (schema, table string, ok bool) {
	rest, ok := skipWords(stmt, "alter", "table")
	if !ok {
		return "", "", false
	}
	rest, _ = skipWords(rest, "if", "exists")
	return readQualified(rest)
}

func parseCreateTableName(stmt string) (schema, table string, ok bool) {
	rest, ok := skipWords(stmt, "create")
	if !ok {
		return "", "", false
	}
	rest, _ = skipWords(rest, "or", "replace")
	for {
		advanced := false
		for _, word := range []string{"global", "local", "temp", "temporary", "unlogged"} {
			next, yes := skipWords(rest, word)
			if yes {
				rest = next
				advanced = true
				break
			}
		}
		if !advanced {
			break
		}
	}
	rest, ok = skipWords(rest, "table")
	if !ok {
		return "", "", false
	}
	rest, _ = skipWords(rest, "if", "not", "exists")
	return readQualified(rest)
}

func parseDropTables(stmt string) ([]DDLObject, bool) {
	rest, ok := skipWords(stmt, "drop", "table")
	if !ok {
		return nil, false
	}
	rest, _ = skipWords(rest, "if", "exists")
	var out []DDLObject
	for strings.TrimSpace(rest) != "" {
		schema, table, next, ok := readQualifiedRest(rest)
		if !ok || table == "" {
			break
		}
		out = append(out, DDLObject{Schema: schema, Table: table})
		rest = strings.TrimSpace(next)
		if strings.HasPrefix(rest, ",") {
			rest = strings.TrimSpace(rest[1:])
			continue
		}
		break
	}
	if len(out) == 0 {
		return nil, false
	}
	return out, true
}

func parseTruncateTable(stmt string) (schema, table string, ok bool) {
	rest, ok := skipWords(stmt, "truncate")
	if !ok {
		return "", "", false
	}
	rest, _ = skipWords(rest, "table")
	return readQualified(rest)
}

// parseCreateRoutineLoadTable 只取 ON 后面的表。任务名可以是 db.name，也可以省略库名。
func parseCreateRoutineLoadTable(stmt string) (schema, table string, ok bool) {
	rest, ok := skipWords(stmt, "create", "routine", "load")
	if !ok {
		return "", "", false
	}
	_, rest, ok = readIdent(rest)
	if !ok {
		return "", "", false
	}
	rest = strings.TrimSpace(rest)
	if strings.HasPrefix(rest, ".") {
		_, rest, ok = readIdent(rest[1:])
		if !ok {
			return "", "", false
		}
	}
	rest, ok = skipWords(rest, "on")
	if !ok {
		return "", "", false
	}
	return readQualified(rest)
}

func readQualified(s string) (schema, table string, ok bool) {
	schema, table, _, ok = readQualifiedRest(s)
	return schema, table, ok && table != ""
}

func readQualifiedRest(s string) (schema, table, rest string, ok bool) {
	first, rest, ok := readIdent(s)
	if !ok {
		return "", "", s, false
	}
	rest = strings.TrimSpace(rest)
	if strings.HasPrefix(rest, ".") {
		second, next, yes := readIdent(rest[1:])
		if !yes {
			return "", "", s, false
		}
		return unquoteIdent(first), unquoteIdent(second), next, true
	}
	return "", unquoteIdent(first), rest, true
}

func skipWords(s string, words ...string) (string, bool) {
	s = strings.TrimSpace(stripSQLComments(s))
	for _, word := range words {
		next, ok := matchWordAt(s, 0, word)
		if !ok {
			return s, false
		}
		s = strings.TrimSpace(s[next:])
	}
	return s, true
}

func readIdent(s string) (ident, rest string, ok bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", s, false
	}
	if s[0] == '`' || s[0] == '"' {
		quote := s[0]
		end := 1
		for end < len(s) {
			if s[end] == quote {
				if end+1 < len(s) && s[end+1] == quote {
					end += 2
					continue
				}
				return s[:end+1], s[end+1:], true
			}
			end++
		}
		return "", s, false
	}
	end := 0
	for end < len(s) {
		c := s[end]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '$' {
			end++
			continue
		}
		break
	}
	if end == 0 {
		return "", s, false
	}
	return s[:end], s[end:], true
}

func unquoteIdent(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && s[0] == '`' && s[len(s)-1] == '`' {
		s = s[1 : len(s)-1]
		s = strings.ReplaceAll(s, "``", "`")
	}
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		s = s[1 : len(s)-1]
		s = strings.ReplaceAll(s, `""`, `"`)
	}
	return strings.TrimSpace(s)
}

// PostgresDDLObjects 取出 PostgreSQL DDL 里要确认已经存在的表。
// public.tbl 的 public 是 schema，不拿来和所选库名比较。
// CREATE TABLE 不要求已存在；同一脚本里先建出的表，后面的语句也不算缺。
func PostgresDDLObjects(sql string) []DDLObject {
	created := map[string]struct{}{}
	seen := map[string]struct{}{}
	var tables []DDLObject
	for _, stmt := range SplitSQL(sql) {
		if statementIsCreateTable(stmt) {
			if schema, table, ok := parseCreateTableName(stmt); ok {
				created[objectKey(schemaOrPublic(schema), table, "")] = struct{}{}
			}
			continue
		}
		for _, obj := range postgresStatementObjects(stmt) {
			if obj.Table == "" {
				continue
			}
			obj.Schema = schemaOrPublic(obj.Schema)
			key := objectKey(obj.Schema, obj.Table, "")
			if _, ok := created[key]; ok {
				continue
			}
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			tables = append(tables, obj)
		}
	}
	return tables
}

func schemaOrPublic(schema string) string {
	schema = strings.TrimSpace(schema)
	if schema == "" {
		return "public"
	}
	return schema
}

func postgresStatementObjects(stmt string) []DDLObject {
	if schema, table, ok := parseAlterTableName(stmt); ok {
		return []DDLObject{{Schema: schema, Table: table}}
	}
	if objs, ok := parseDropTables(stmt); ok {
		return objs
	}
	if schema, table, ok := parseTruncateTable(stmt); ok {
		return []DDLObject{{Schema: schema, Table: table}}
	}
	if schema, table, ok := parseCommentRelation(stmt); ok {
		return []DDLObject{{Schema: schema, Table: table}}
	}
	if schema, table, ok := parseTriggerTable(stmt); ok {
		return []DDLObject{{Schema: schema, Table: table}}
	}
	return nil
}

func parseCommentRelation(stmt string) (schema, table string, ok bool) {
	rest, ok := skipWords(stmt, "comment", "on")
	if !ok {
		return "", "", false
	}
	kind, rest, ok := readIdent(rest)
	if !ok {
		return "", "", false
	}
	switch strings.ToLower(kind) {
	case "column":
		schema, table, rest, ok = readQualifiedRest(rest)
		if !ok {
			return "", "", false
		}
		rest = strings.TrimSpace(rest)
		if !strings.HasPrefix(rest, ".") {
			return "", "", false
		}
		return schema, table, table != ""
	case "table":
		rest, _ = skipWords(rest, "only")
		return readQualified(rest)
	default:
		return "", "", false
	}
}

func parseTriggerTable(stmt string) (schema, table string, ok bool) {
	rest, ok := skipWords(stmt, "create")
	if !ok {
		return "", "", false
	}
	rest, _ = skipWords(rest, "or", "replace")
	rest, _ = skipWords(rest, "constraint")
	rest, ok = skipWords(rest, "trigger")
	if !ok {
		return "", "", false
	}
	_, rest, ok = readIdent(rest)
	if !ok {
		return "", "", false
	}
	for strings.TrimSpace(rest) != "" {
		if next, yes := skipWords(rest, "on"); yes {
			return readQualified(next)
		}
		_, next, yes := readIdent(rest)
		if !yes {
			break
		}
		rest = next
	}
	return "", "", false
}
