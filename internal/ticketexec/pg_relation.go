package ticketexec

import (
	"context"
	"fmt"
	"strings"
	"time"

	"auto-dba/internal/sqlcheck"
)

// ProbePostgresRelations 用一条目录查询确认这些表在不在。返回缺失的 schema.table。
func ProbePostgresRelations(ctx context.Context, t Target, tables []sqlcheck.DDLObject) ([]string, error) {
	if len(tables) == 0 {
		return nil, nil
	}
	if strings.TrimSpace(t.Host) == "" || t.Port <= 0 {
		return nil, fmt.Errorf("实例未配置连接主机或端口")
	}
	if strings.TrimSpace(t.Username) == "" {
		return nil, fmt.Errorf("实例未配置执行账号")
	}
	if strings.TrimSpace(t.DBName) == "" {
		return nil, fmt.Errorf("工单未指定数据库")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	db, err := openPostgres(t, 12*time.Second)
	if err != nil {
		return nil, fmt.Errorf("连接失败: %w", err)
	}
	defer db.Close()
	if err = db.PingContext(ctx); err != nil {
		return nil, fmt.Errorf("连接失败: %w", err)
	}
	query, args := postgresRelationQuery(tables)
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("连接失败: %w", err)
	}
	defer rows.Close()
	found := map[string]struct{}{}
	for rows.Next() {
		var schema, table string
		if err := rows.Scan(&schema, &table); err != nil {
			return nil, err
		}
		found[postgresRelationKey(schema, table)] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var missing []string
	for _, table := range tables {
		schema := strings.TrimSpace(table.Schema)
		if schema == "" {
			schema = "public"
		}
		if _, ok := found[postgresRelationKey(schema, table.Table)]; ok {
			continue
		}
		missing = append(missing, schema+"."+strings.TrimSpace(table.Table))
	}
	return missing, nil
}

func postgresRelationQuery(tables []sqlcheck.DDLObject) (string, []any) {
	var b strings.Builder
	args := make([]any, 0, len(tables)*2)
	b.WriteString(`SELECT n.nspname, c.relname
FROM pg_catalog.pg_class c
JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
WHERE c.relkind IN ('r','p','v','m','f') AND (lower(n.nspname), lower(c.relname)) IN (`)
	n := 1
	for i, table := range tables {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, "($%d,$%d)", n, n+1)
		n += 2
		schema := strings.ToLower(strings.TrimSpace(table.Schema))
		if schema == "" {
			schema = "public"
		}
		args = append(args, schema, strings.ToLower(strings.TrimSpace(table.Table)))
	}
	b.WriteByte(')')
	return b.String(), args
}

func postgresRelationKey(schema, table string) string {
	return strings.ToLower(strings.TrimSpace(schema)) + "\x00" + strings.ToLower(strings.TrimSpace(table))
}

// PostgresMissingRelationSQL 给执行器跑的一条目录核对。缺表时异常文本以 missing_relation: 开头。
func PostgresMissingRelationSQL(tables []sqlcheck.DDLObject) string {
	if len(tables) == 0 {
		return ""
	}
	var values []string
	for _, table := range tables {
		schema := strings.ToLower(strings.TrimSpace(table.Schema))
		if schema == "" {
			schema = "public"
		}
		name := strings.ToLower(strings.TrimSpace(table.Table))
		values = append(values, "("+quotePGLiteral(schema)+","+quotePGLiteral(name)+")")
	}
	return `DO $$
DECLARE missing text;
BEGIN
  SELECT string_agg(s || '.' || t, ', ') INTO missing
  FROM (VALUES ` + strings.Join(values, ",") + `) AS v(s, t)
  WHERE NOT EXISTS (
    SELECT 1 FROM pg_catalog.pg_class c
    JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
    WHERE lower(n.nspname) = v.s AND lower(c.relname) = v.t
      AND c.relkind IN ('r','p','v','m','f')
  );
  IF missing IS NOT NULL THEN
    RAISE EXCEPTION 'missing_relation: %', missing;
  END IF;
END $$;`
}

func quotePGLiteral(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}
