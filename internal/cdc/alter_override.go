package cdc

import (
	"context"
	"database/sql"
	"fmt"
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

// execAlterOverride 按用户改过的迁移 SQL 执行。不论文本里的顺序，先执行全部 ALTER 并逐表等待加列完成，
// 再按原顺序执行 PAUSE / STOP / CREATE 等其余语句。ALTER 或等待失败即返回，不动 Routine Load。
// PAUSE / STOP 失败只告警（任务可能已停或不存在），ALTER 遇到列已存在跳过后仍等待。
func execAlterOverride(ctx context.Context, db *sql.DB, targetDB, text string, logf func(level, msg string), wait func(table string) error) ([]string, error) {
	stmts := SplitSQLStatements(text)
	if len(stmts) == 0 {
		return nil, fmt.Errorf("改过的迁移 SQL 为空")
	}
	isAlter := func(stmt string) bool {
		return strings.HasPrefix(strings.ToUpper(strings.Join(strings.Fields(stmt), " ")), "ALTER TABLE")
	}
	var done []string
	for _, stmt := range stmts {
		if !isAlter(stmt) {
			continue
		}
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			if !srAlreadyExists(err) {
				return done, fmt.Errorf("%s: %w", stmt, err)
			}
			logf("INFO", "列已存在，跳过："+stmt)
		} else {
			logf("INFO", stmt)
			done = append(done, stmt+";")
		}
		if m := alterTableNameRe.FindStringSubmatch(stmt); len(m) == 2 && wait != nil {
			if werr := wait(m[1]); werr != nil {
				return done, werr
			}
		}
	}
	for _, stmt := range stmts {
		if isAlter(stmt) {
			continue
		}
		upper := strings.ToUpper(strings.Join(strings.Fields(stmt), " "))
		_, err := db.ExecContext(ctx, stmt)
		if err != nil {
			if strings.HasPrefix(upper, "PAUSE ROUTINE LOAD") || strings.HasPrefix(upper, "STOP ROUTINE LOAD") {
				logf("WARN", stmt+"："+err.Error())
				continue
			}
			return done, fmt.Errorf("%s: %w", stmt, err)
		}
		logf("INFO", stmt)
		done = append(done, stmt+";")
	}
	return done, nil
}
