package dbmig

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"auto-dba/internal/store"
)

func uncollectedDiffs(notes []string) []SchemaDiffItem {
	var out []SchemaDiffItem
	seen := map[string]struct{}{}
	for _, n := range notes {
		n = strings.TrimSpace(n)
		if n == "" {
			continue
		}
		if _, ok := seen[n]; ok {
			continue
		}
		seen[n] = struct{}{}
		out = append(out, SchemaDiffItem{Kind: "uncollected", Name: n, Message: n + "无法采集"})
	}
	return out
}

func finishTableDiff(table string, diffs []SchemaDiffItem) TableSchemaDiff {
	real := 0
	var notes []string
	for _, d := range diffs {
		if d.Kind == "uncollected" {
			if strings.TrimSpace(d.Message) != "" {
				notes = append(notes, d.Message)
			}
			continue
		}
		real++
	}
	if real == 0 {
		msg := "结构一致"
		if len(notes) > 0 {
			msg = "列一致；" + strings.Join(notes, "；")
		}
		return TableSchemaDiff{Table: table, Status: "match", Message: msg, Diffs: diffs}
	}
	return TableSchemaDiff{Table: table, Status: "differ", Message: fmt.Sprintf("%d 处差异", real), Diffs: diffs}
}

// CollectedColumn 是执行器元数据带回的一列。
type CollectedColumn struct {
	Name string
	Def  string
}

// CompareNamedTables 比较两侧可以不同名的表。采集语句失败时记为无法采集，不向外返回错误。
func CompareNamedTables(ctx context.Context, left, right *sql.DB, engine, leftSchema, rightSchema, leftTable, rightTable string) TableSchemaDiff {
	display := leftTable
	if !strings.EqualFold(leftTable, rightTable) {
		display = leftTable
	}
	engine = store.NormalizeDBType(engine)
	switch engine {
	case "postgres":
		ls, err := fetchPGTableSchemaInfo(ctx, left, leftSchema, leftTable)
		if err != nil {
			return TableSchemaDiff{Table: display, Status: "differ", Message: "左侧无法采集：" + err.Error()}
		}
		rs, err := fetchPGTableSchemaInfo(ctx, right, rightSchema, rightTable)
		if err != nil {
			return TableSchemaDiff{Table: display, Status: "differ", Message: "右侧无法采集：" + err.Error()}
		}
		return finishTableDiff(display, diffPGTableSchema(ls, rs))
	default:
		ls, err := fetchMySQLTableInfo(ctx, left, leftTable)
		if err != nil {
			return TableSchemaDiff{Table: display, Status: "differ", Message: "左侧无法采集：" + err.Error()}
		}
		rs, err := fetchMySQLTableInfo(ctx, right, rightTable)
		if err != nil {
			return TableSchemaDiff{Table: display, Status: "differ", Message: "右侧无法采集：" + err.Error()}
		}
		diffs := diffMySQLTableSchema(ls, rs)
		diffs = append(diffs, uncollectedDiffs(ls.Uncollected)...)
		diffs = append(diffs, uncollectedDiffs(rs.Uncollected)...)
		return finishTableDiff(display, diffs)
	}
}

// CollectTableColumns 从直连库读取列定义，供和执行器结果对齐。
func CollectTableColumns(ctx context.Context, db *sql.DB, engine, schema, table string) ([]CollectedColumn, error) {
	if db == nil || strings.TrimSpace(table) == "" {
		return nil, nil
	}
	switch store.NormalizeDBType(engine) {
	case "postgres":
		cols, err := fetchPGColumnsInfo(ctx, db, schema, table)
		if err != nil {
			return nil, err
		}
		out := make([]CollectedColumn, 0, len(cols))
		for _, c := range cols {
			null := "null=false"
			if !c.NotNull {
				null = "null=true"
			}
			out = append(out, CollectedColumn{Name: c.Name, Def: c.DataType + " " + null})
		}
		return out, nil
	default:
		cols, err := fetchMySQLColumns(ctx, db, table)
		if err != nil {
			return nil, err
		}
		out := make([]CollectedColumn, 0, len(cols))
		for _, c := range cols {
			null := "null=false"
			if c.Nullable {
				null = "null=true"
			}
			out = append(out, CollectedColumn{Name: c.Name, Def: c.Type + " " + null})
		}
		return out, nil
	}
}

// DiffCollectedColumns 用执行器带回的列做对比。索引没有带回时记为无法采集。
func DiffCollectedColumns(table string, left, right []CollectedColumn, remoteNotes []string) TableSchemaDiff {
	diffs := diffCollected(left, right)
	diffs = append(diffs, uncollectedDiffs(remoteNotes)...)
	return finishTableDiff(table, diffs)
}

func diffCollected(left, right []CollectedColumn) []SchemaDiffItem {
	lmap := map[string]CollectedColumn{}
	rmap := map[string]CollectedColumn{}
	for _, c := range left {
		lmap[strings.ToLower(c.Name)] = c
	}
	for _, c := range right {
		rmap[strings.ToLower(c.Name)] = c
	}
	all := map[string]struct{}{}
	for k := range lmap {
		all[k] = struct{}{}
	}
	for k := range rmap {
		all[k] = struct{}{}
	}
	var diffs []SchemaDiffItem
	for _, k := range sortedKeys(all) {
		lc, lok := lmap[k]
		rc, rok := rmap[k]
		switch {
		case !lok:
			diffs = append(diffs, SchemaDiffItem{Kind: "column", Name: rc.Name, Right: rc.Def, Message: "仅目标端有该列"})
		case !rok:
			diffs = append(diffs, SchemaDiffItem{Kind: "column", Name: lc.Name, Left: lc.Def, Message: "仅源端有该列"})
		default:
			if !strings.EqualFold(lc.Def, rc.Def) {
				diffs = append(diffs, SchemaDiffItem{Kind: "column", Name: lc.Name, Left: lc.Def, Right: rc.Def, Message: "列定义不一致"})
			}
		}
	}
	return diffs
}

// ListBaseTablesTolerant 先查 information_schema。MySQL 协议库被拒绝时改用 SHOW TABLES。
func ListBaseTablesTolerant(ctx context.Context, db *sql.DB, engine, schema string) ([]string, error) {
	names, err := listTableNames(ctx, db, engine, schema)
	if err == nil {
		return names, nil
	}
	if store.NormalizeDBType(engine) == "postgres" {
		return nil, err
	}
	shown, showErr := listShowTables(ctx, db)
	if showErr != nil {
		return nil, err
	}
	return shown, nil
}

func listShowTables(ctx context.Context, db *sql.DB) ([]string, error) {
	rows, err := db.QueryContext(ctx, `SHOW TABLES`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		cols, err := rows.Columns()
		if err != nil {
			return nil, err
		}
		vals := make([]sql.NullString, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		if len(vals) > 0 && vals[0].Valid && vals[0].String != "" {
			out = append(out, vals[0].String)
		}
	}
	return out, rows.Err()
}

// RelationKind 只查这一个名字，不列出全库。返回 base、view 或空。
func RelationKind(ctx context.Context, db *sql.DB, engine, schema, name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || db == nil {
		return "", nil
	}
	var q string
	var args []any
	if store.NormalizeDBType(engine) == "postgres" {
		if schema == "" {
			schema = "public"
		}
		q = `SELECT table_type FROM information_schema.tables WHERE table_schema=$1 AND table_name=$2`
		args = []any{schema, name}
	} else {
		q = `SELECT table_type FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name=?`
		args = []any{name}
	}
	var kind string
	err := db.QueryRowContext(ctx, q, args...).Scan(&kind)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	switch strings.ToUpper(strings.TrimSpace(kind)) {
	case "BASE TABLE":
		return "base", nil
	case "VIEW":
		return "view", nil
	default:
		if kind != "" {
			return "view", nil
		}
		return "", nil
	}
}

// LookupView 点名对象不在基表名单里时，确认它是不是视图。语句不被接受时 ok 为 false，err 带回原因。
func LookupView(ctx context.Context, db *sql.DB, engine, schema, name string) (bool, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return false, nil
	}
	var q string
	var args []any
	if store.NormalizeDBType(engine) == "postgres" {
		if schema == "" {
			schema = "public"
		}
		q = `SELECT table_name FROM information_schema.tables WHERE table_schema=$1 AND table_type='VIEW' AND table_name=$2`
		args = []any{schema, name}
	} else {
		q = `SELECT table_name FROM information_schema.tables WHERE table_schema=DATABASE() AND table_type='VIEW' AND table_name=?`
		args = []any{name}
	}
	var got string
	err := db.QueryRowContext(ctx, q, args...).Scan(&got)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return got != "", nil
}
