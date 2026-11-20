package cdc

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"strings"
	"time"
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

// execAlterOverride 按用户改过的迁移 SQL 逐条执行。PAUSE / STOP 失败只告警（任务可能已停或不存在），
// ALTER 遇到列已存在跳过，其它语句失败即返回。
func execAlterOverride(ctx context.Context, db *sql.DB, targetDB, text string, logf func(level, msg string)) ([]string, error) {
	stmts := SplitSQLStatements(text)
	if len(stmts) == 0 {
		return nil, fmt.Errorf("改过的迁移 SQL 为空")
	}
	var done []string
	for _, stmt := range stmts {
		upper := strings.ToUpper(strings.Join(strings.Fields(stmt), " "))
		_, err := db.ExecContext(ctx, stmt)
		switch {
		case strings.HasPrefix(upper, "PAUSE ROUTINE LOAD"), strings.HasPrefix(upper, "STOP ROUTINE LOAD"):
			if err != nil {
				logf("WARN", stmt+"："+err.Error())
				continue
			}
		case strings.HasPrefix(upper, "ALTER TABLE"):
			if err != nil {
				if srAlreadyExists(err) {
					logf("INFO", "列已存在，跳过："+stmt)
					continue
				}
				return done, fmt.Errorf("%s: %w", stmt, err)
			}
			if m := alterTableNameRe.FindStringSubmatch(stmt); len(m) == 2 {
				if werr := WaitSRAlterColumn(ctx, db, targetDB, m[1], 90*time.Second); werr != nil {
					logf("WARN", "等待 schema change: "+werr.Error())
				}
			}
		default:
			if err != nil {
				return done, fmt.Errorf("%s: %w", stmt, err)
			}
		}
		logf("INFO", stmt)
		done = append(done, stmt+";")
	}
	return done, nil
}
