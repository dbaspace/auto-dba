package ticketexec

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"

	"auto-dba/internal/sqlcheck"
)

// ExplainHit 是一条语句的 EXPLAIN 结果。ErrText 为空表示目标库能解析该语句。
type ExplainHit struct {
	SQL     string
	ErrText string
}

// ExplainSQL 给单条语句加上 EXPLAIN。事务控制语句不探测。
func ExplainSQL(stmt string) string {
	if isDMLTxnControlStatement(stmt) {
		return ""
	}
	s := strings.TrimSpace(stmt)
	s = strings.TrimRight(s, "; \t\r\n")
	s = strings.TrimSpace(s)
	if s == "" || sqlcheck.IsBareCTE(s) || sqlcheck.IsBareCTE(stripOneExplain(s)) {
		return ""
	}
	head := strings.ToUpper(strings.TrimSpace(stripLeadingComments(s)))
	if strings.HasPrefix(head, "EXPLAIN") {
		return s
	}
	return "EXPLAIN " + s
}

// stripOneExplain 去掉句首的 EXPLAIN，便于识别「EXPLAIN + 残缺 CTE」。
func stripOneExplain(s string) string {
	t := strings.TrimSpace(stripLeadingComments(s))
	if len(t) < len("EXPLAIN") || !strings.EqualFold(t[:len("EXPLAIN")], "EXPLAIN") {
		return t
	}
	if len(t) > len("EXPLAIN") && isIdentByte(t[len("EXPLAIN")]) {
		return t
	}
	return strings.TrimSpace(t[len("EXPLAIN"):])
}

func isIdentByte(b byte) bool {
	return b == '_' || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

// IsMissingRelation 判断 EXPLAIN 失败是不是目标表不存在。
// 缺列、类型不匹配等其它错误返回 false。
func IsMissingRelation(msg string) bool {
	m := strings.ToLower(msg)
	if strings.TrimSpace(m) == "" {
		return false
	}
	if strings.Contains(m, "sqlstate 42p01") || strings.Contains(m, "error 1146") {
		return true
	}
	if strings.Contains(m, "unknown table") {
		return true
	}
	// StarRocks 分析 ALTER / EXPLAIN 时的缺表：Table db.t is not found。缺列不在此列。
	if strings.Contains(m, "is not found") && strings.Contains(m, "table") && !strings.Contains(m, "column") {
		return true
	}
	missing := strings.Contains(m, "does not exist") || strings.Contains(m, "doesn't exist")
	if !missing {
		return false
	}
	if strings.Contains(m, "column") {
		return false
	}
	return strings.Contains(m, "relation") || strings.Contains(m, "table")
}

var missingRelationPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)relation\s+"([^"]+)"`),
	regexp.MustCompile(`(?i)unknown\s+table\s+'([^']+)'`),
	regexp.MustCompile(`(?i)unknown\s+table\s+"([^"]+)"`),
	regexp.MustCompile(`(?i)table\s+'([^']+)'`),
}

// RelationCreatedEarlier 为真时，缺的表会由本脚本更早的 CREATE TABLE 建出来。
func RelationCreatedEarlier(prev []string, msg string) bool {
	names := missingRelationNames(msg)
	if len(names) == 0 || len(prev) == 0 {
		return false
	}
	for _, stmt := range prev {
		for _, name := range names {
			if stmtCreatesRelation(stmt, name) {
				return true
			}
		}
	}
	return false
}

func missingRelationNames(msg string) []string {
	var out []string
	seen := map[string]bool{}
	for _, re := range missingRelationPatterns {
		for _, m := range re.FindAllStringSubmatch(msg, -1) {
			if len(m) < 2 {
				continue
			}
			name := strings.TrimSpace(m[1])
			if name == "" || seen[name] {
				continue
			}
			seen[name] = true
			out = append(out, name)
		}
	}
	return out
}

func stmtCreatesRelation(stmt, name string) bool {
	table := name
	if i := strings.LastIndex(name, "."); i >= 0 {
		table = name[i+1:]
	}
	table = strings.Trim(table, `"'`)
	if table == "" || len(table) > 128 {
		return false
	}
	quoted := regexp.QuoteMeta(table)
	re := regexp.MustCompile(`(?i)\bcreate\s+(?:temp(?:orary)?\s+)?table\s+(?:if\s+not\s+exists\s+)?(?:(?:"[^"]+"|` + "`" + `[^` + "`" + `]+` + "`" + `|\w+)\s*\.\s*)?(?:"` + quoted + `"|` + "`" + quoted + "`" + `|\b` + quoted + `\b)`)
	return re.MatchString(stmt)
}

// PingTarget 打开目标库并确认能连上。库不存在时返回驱动错误，不执行 SQL。
func PingTarget(ctx context.Context, t Target) error {
	if strings.TrimSpace(t.Host) == "" || t.Port <= 0 {
		return fmt.Errorf("实例未配置连接主机或端口")
	}
	if strings.TrimSpace(t.Username) == "" {
		return fmt.Errorf("实例未配置执行账号")
	}
	if strings.TrimSpace(t.DBName) == "" {
		return fmt.Errorf("工单未指定数据库")
	}
	var (
		db  *sql.DB
		err error
	)
	if EngineOf(t.DBType) == "postgres" {
		db, err = openPostgres(t, 20*time.Second)
	} else {
		db, err = openMySQL(t)
	}
	if err != nil {
		return fmt.Errorf("连接失败: %w", err)
	}
	defer db.Close()
	pingCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	if err = db.PingContext(pingCtx); err != nil {
		return fmt.Errorf("连接失败: %w", err)
	}
	return nil
}

// ProbeExplain 在目标库逐条 EXPLAIN，不写入数据。连接失败时返回 error。
func ProbeExplain(ctx context.Context, t Target, stmts []string) ([]ExplainHit, error) {
	if strings.TrimSpace(t.Host) == "" || t.Port <= 0 {
		return nil, fmt.Errorf("实例未配置连接主机或端口")
	}
	if strings.TrimSpace(t.Username) == "" {
		return nil, fmt.Errorf("实例未配置执行账号")
	}
	if strings.TrimSpace(t.DBName) == "" {
		return nil, fmt.Errorf("工单未指定数据库")
	}
	stmts = filterDMLTxnControlStatements(stmts)
	var (
		db  *sql.DB
		err error
	)
	switch EngineOf(t.DBType) {
	case "postgres":
		db, err = openPostgres(t, 20*time.Second)
	case "starrocks":
		db, err = openExplainStarRocks(t)
	default:
		return nil, fmt.Errorf("不支持的引擎")
	}
	if err != nil {
		return nil, fmt.Errorf("连接失败: %w", err)
	}
	defer db.Close()
	if err = db.PingContext(ctx); err != nil {
		return nil, fmt.Errorf("连接失败: %w", err)
	}
	hits := make([]ExplainHit, 0, len(stmts))
	for _, stmt := range stmts {
		q := ExplainSQL(stmt)
		if q == "" {
			continue
		}
		if err = ctx.Err(); err != nil {
			return nil, fmt.Errorf("连接失败: %w", err)
		}
		stmtCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		rows, qerr := db.QueryContext(stmtCtx, q)
		if rows != nil {
			_ = rows.Close()
		}
		cancel()
		hit := ExplainHit{SQL: stmt}
		if qerr != nil {
			if ctx.Err() != nil {
				return nil, fmt.Errorf("连接失败: %w", ctx.Err())
			}
			hit.ErrText = formatExecErr(qerr)
		}
		hits = append(hits, hit)
	}
	return hits, nil
}

// openExplainStarRocks 用文本协议发 EXPLAIN。预处理协议下 StarRocks 会拒绝这条语句。
func openExplainStarRocks(t Target) (*sql.DB, error) {
	cfg := mysql.NewConfig()
	cfg.User = t.Username
	cfg.Passwd = t.Password
	cfg.Net = "tcp"
	cfg.Addr = fmt.Sprintf("%s:%d", t.Host, t.Port)
	cfg.DBName = connectDB(t)
	cfg.Timeout = 8 * time.Second
	cfg.ReadTimeout = 8 * time.Second
	cfg.WriteTimeout = 8 * time.Second
	cfg.InterpolateParams = true
	cfg.Params = map[string]string{"charset": "utf8mb4"}
	db, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		return nil, err
	}
	db.SetConnMaxLifetime(20 * time.Second)
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(0)
	return db, nil
}

func isExplainStmt(stmt string) bool {
	head := strings.ToUpper(strings.TrimSpace(stripLeadingComments(stmt)))
	return strings.HasPrefix(head, "EXPLAIN")
}

// execStarRocksExplain 用文本协议执行 EXPLAIN。预处理协议下 StarRocks 会直接拒绝，表不存在也就看不出来。
func execStarRocksExplain(ctx context.Context, t Target, stmt string, collect *Result, started time.Time) error {
	db, err := openExplainStarRocks(t)
	if err != nil {
		collect.appendFailure(t, stmt, started, err)
		return err
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, stmt)
	if rows != nil {
		_ = rows.Close()
	}
	if err != nil {
		collect.appendFailure(t, stmt, started, err)
		return err
	}
	collect.appendSuccess(t, stmt, started, time.Now(), 0)
	return nil
}
