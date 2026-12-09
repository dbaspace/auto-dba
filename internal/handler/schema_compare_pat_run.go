package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"auto-dba/internal/dbmig"
	"auto-dba/internal/secret"
	"auto-dba/internal/sqlexec"
	"auto-dba/internal/store"
)

type openedSide struct {
	label  string
	which  string
	conn   *sql.DB
	names  []string
	cols   map[string][]dbmig.CollectedColumn
	notes  []string
	remote bool
	exec   *sqlexec.Executor
	inst   *store.Instance
	dbName string
	schema string
}

func (h *MigrationHandler) runPATSchemaCompare(taskID string) {
	t, err := h.Store.GetSchemaCompareTask(taskID, false)
	if err != nil || t == nil {
		return
	}
	opts := decodePATCompareOptions(t.OptionsJSON)
	if !opts.PAT {
		return
	}
	_ = h.Store.MarkSchemaCompareRunning(taskID)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	leftInst, err := h.Store.GetInstance(t.LeftInstanceID)
	if err != nil || leftInst == nil {
		_ = h.Store.FailSchemaCompareTask(taskID, "左侧实例不存在")
		return
	}
	rightInst, err := h.Store.GetInstance(t.RightInstanceID)
	if err != nil || rightInst == nil {
		_ = h.Store.FailSchemaCompareTask(taskID, "右侧实例不存在")
		return
	}
	localCodes, execs, err := h.patCompareExecutors()
	if err != nil {
		_ = h.Store.FailSchemaCompareTask(taskID, err.Error())
		return
	}
	schema := opts.Schema
	left, lerr := h.openPATSide(ctx, "左侧", opts.LeftLabel, leftInst, t.LeftDB, schema, t.Engine, opts.Filters, localCodes, execs)
	if lerr != nil {
		_ = h.Store.FailSchemaCompareTask(taskID, lerr.Error())
		closeOpened(left)
		return
	}
	defer closeOpened(left)
	right, rerr := h.openPATSide(ctx, "右侧", opts.RightLabel, rightInst, t.RightDB, schema, t.Engine, opts.Filters, localCodes, execs)
	if rerr != nil {
		_ = h.Store.FailSchemaCompareTask(taskID, rerr.Error())
		return
	}
	defer closeOpened(right)

	_ = h.Store.UpdateSchemaCompareProgress(taskID, 40, "比对表结构")
	buckets := dbmig.PlanShardCompare(left.names, right.names, opts.Filters)
	if err := h.ensurePATColumns(ctx, left, buckets); err != nil {
		_ = h.Store.FailSchemaCompareTask(taskID, err.Error())
		return
	}
	if err := h.ensurePATColumns(ctx, right, buckets); err != nil {
		_ = h.Store.FailSchemaCompareTask(taskID, err.Error())
		return
	}
	items := make([]dbmig.TableSchemaDiff, 0, len(buckets))
	var fixParts []string
	for _, bucket := range buckets {
		item := h.diffPATBucket(ctx, t.Engine, schema, left, right, bucket)
		if bucket.Grouped && len(bucket.Left) > 0 && len(bucket.Right) > 0 {
			if note := h.intraPAT(ctx, t.Engine, schema, left, right, bucket); note != "" {
				if item.Message != "" {
					item.Message += "；"
				}
				item.Message += note
			}
		}
		if left.conn != nil && (item.Status == "differ" || item.Status == "left_only") {
			physical := item.Table
			one, ferr := dbmig.BuildSchemaFixSQL(ctx, left.conn, t.Engine, schema, schema, []dbmig.TableSchemaDiff{item})
			if ferr != nil {
				one = "-- 生成修复 SQL 失败: " + ferr.Error() + "\n"
			}
			if bucket.Grouped {
				rep := bucket.LeftRep
				if rep == "" {
					rep = physical
				}
				one = dbmig.ShardFixComment(bucket.Prefix, opts.LeftLabel, opts.RightLabel, rep, len(bucket.Left), len(bucket.Right)) + one
			}
			item.FixSQL = one
			if strings.TrimSpace(one) != "" {
				fixParts = append(fixParts, one)
			}
		} else if left.remote && (item.Status == "differ" || item.Status == "left_only") {
			item.FixSQL = "-- 源端经执行器采集，未生成修复 SQL。请在源端可直连时再取修复语句。\n"
		}
		if bucket.Grouped && bucket.Prefix != "" {
			item.Table = bucket.Prefix
		}
		items = append(items, item)
	}
	text := dbmig.ExplainCompare(opts.LeftLabel, opts.RightLabel, buckets, items)
	for _, note := range append(append([]string{}, left.notes...), right.notes...) {
		if strings.TrimSpace(note) != "" && !strings.Contains(text, note) {
			text += "\n" + note
		}
	}
	match, differ, leftOnly, rightOnly := 0, 0, 0, 0
	for _, it := range items {
		switch it.Status {
		case "match":
			match++
		case "differ":
			differ++
		case "left_only":
			leftOnly++
		case "right_only":
			rightOnly++
		}
	}
	summary := map[string]any{
		"total": len(items), "match": match, "differ": differ,
		"left_only": leftOnly, "right_only": rightOnly,
		"engine": t.Engine, "text": text,
		"left_label": opts.LeftLabel, "right_label": opts.RightLabel,
	}
	raw, err := json.Marshal(items)
	if err != nil {
		_ = h.Store.FailSchemaCompareTask(taskID, "序列化结果失败: "+err.Error())
		return
	}
	fixSQL := strings.Join(fixParts, "\n")
	if strings.TrimSpace(fixSQL) == "" {
		fixSQL = "-- 无需生成修复 SQL\n-- 源端(左) → 目标端(右)；仅生成新增/对齐类语句，请人工审核后执行\n"
	}
	if err := h.Store.SaveSchemaCompareResult(taskID, summary, string(raw), fixSQL); err != nil {
		_ = h.Store.FailSchemaCompareTask(taskID, "保存结果失败: "+err.Error())
	}
}

func closeOpened(side *openedSide) {
	if side != nil && side.conn != nil {
		_ = side.conn.Close()
	}
}

func (h *MigrationHandler) patCompareExecutors() ([]string, []sqlexec.Executor, error) {
	raw, err := h.Store.GetGlobalArg(store.ArgTicketLocalIDC)
	if err != nil {
		return nil, nil, err
	}
	rows, err := h.Store.ListSQLExecutors()
	if err != nil {
		return nil, nil, err
	}
	execs := make([]sqlexec.Executor, 0, len(rows))
	for _, row := range rows {
		pass, decErr := secret.Decrypt(h.Secret, row.PasswordEnc)
		if decErr != nil {
			pass = ""
		}
		execs = append(execs, sqlexec.Executor{
			ID: row.ID, Name: row.Name, BaseURL: row.BaseURL,
			Username: row.Username, Password: pass, EnvCodes: row.EnvCodes, Enabled: row.Enabled,
		})
	}
	return splitCodes(raw), execs, nil
}

func (h *MigrationHandler) openPATSide(ctx context.Context, which, label string, inst *store.Instance, dbName, schema, engine string, filters, localCodes []string, execs []sqlexec.Executor) (*openedSide, error) {
	side := &openedSide{label: label, which: which, cols: map[string][]dbmig.CollectedColumn{}}
	dec := sqlexec.Decide(inst.IDC, localCodes, execs)
	switch dec.Mode {
	case sqlexec.ModeMissing:
		return nil, fmt.Errorf("%s不在本机环境，且没有已绑定的 SQL 执行器", which)
	case sqlexec.ModeRemote:
		if dec.Executor == nil {
			return nil, fmt.Errorf("%s没有可用的 SQL 执行器", which)
		}
		side.remote = true
		side.exec = dec.Executor
		side.inst = inst
		side.dbName = dbName
		side.schema = schema
		if err := h.fillPATSideRemote(ctx, side, dec.Executor, inst, dbName, schema, filters); err != nil {
			return nil, err
		}
		return side, nil
	default:
		conn, err := dbmig.OpenInstance(ctx, inst, h.Secret, dbName)
		if err != nil {
			return nil, fmt.Errorf("连接%s失败: %s", which, err.Error())
		}
		side.conn = conn
		names, notes := loadLocalNames(ctx, conn, engine, schema, filters)
		side.names = names
		side.notes = notes
		return side, nil
	}
}

func loadLocalNames(ctx context.Context, conn *sql.DB, engine, schema string, filters []string) ([]string, []string) {
	filters = cleanCompareFilters(filters)
	if len(filters) == 0 {
		names, err := dbmig.ListBaseTablesTolerant(ctx, conn, engine, schema)
		if err != nil {
			return nil, []string{"表名无法采集：" + err.Error()}
		}
		return names, nil
	}
	var exact []string
	var missed []string
	var notes []string
	for _, name := range filters {
		kind, err := dbmig.RelationKind(ctx, conn, engine, schema, name)
		if err != nil {
			notes = append(notes, name+"无法采集："+err.Error())
			missed = append(missed, name)
			continue
		}
		if kind != "" {
			exact = append(exact, name)
			continue
		}
		missed = append(missed, name)
	}
	if len(missed) == 0 {
		return exact, notes
	}
	all, err := dbmig.ListBaseTablesTolerant(ctx, conn, engine, schema)
	if err != nil {
		notes = append(notes, "表名无法采集："+err.Error())
		return append(exact, missed...), notes
	}
	return all, notes
}

func (h *MigrationHandler) fillPATSideRemote(ctx context.Context, side *openedSide, exec *sqlexec.Executor, inst *store.Instance, dbName, schema string, filters []string) error {
	plain, err := secret.Decrypt(h.Secret, inst.Password)
	if err != nil {
		return fmt.Errorf("%s解密实例密码失败", side.which)
	}
	host := strings.TrimSpace(inst.Host)
	if host == "" {
		host = strings.TrimSpace(inst.DomainName)
	}
	target := sqlexec.Target{
		InstanceID: inst.ID, InstanceName: inst.Name, Host: host, Port: inst.Port,
		Username: inst.Username, Password: plain, DBType: inst.DBType, Env: inst.IDC,
	}
	filters = cleanCompareFilters(filters)
	if len(filters) > 0 {
		res, err := h.patMeta(ctx, exec, target, dbName, schema, filters)
		if err != nil {
			return sideMetaErr(side.which, err)
		}
		applyMetaColumns(side, res)
		if len(side.names) == len(filters) {
			side.notes = append(side.notes, side.which+"索引无法采集")
			return nil
		}
		side.names = nil
		side.cols = map[string][]dbmig.CollectedColumn{}
	}
	res, err := h.patMeta(ctx, exec, target, dbName, schema, nil)
	if err != nil {
		return sideMetaErr(side.which, err)
	}
	if res.Error != "" {
		side.notes = append(side.notes, side.which+"无法采集："+res.Error)
	}
	side.names = append([]string{}, res.Tables...)
	side.notes = append(side.notes, side.which+"索引无法采集")
	return nil
}

func (h *MigrationHandler) patMeta(ctx context.Context, exec *sqlexec.Executor, target sqlexec.Target, dbName, schema string, tables []string) (sqlexec.MetaDBResult, error) {
	resp, err := sqlexec.FetchMeta(ctx, exec.BaseURL, exec.Username, exec.Password, sqlexec.MetaRequest{
		Target: target,
		Databases: []sqlexec.MetaDB{{
			DBName: dbName, Schema: schema, ColumnTables: tables,
		}},
	})
	if err != nil {
		which := "执行器"
		if errors.Is(err, sqlexec.ErrMetaUnsupported) {
			return sqlexec.MetaDBResult{}, fmt.Errorf("%s过旧，没有 /v1/sql/meta", which)
		}
		return sqlexec.MetaDBResult{}, fmt.Errorf("执行器采集失败: %s", err.Error())
	}
	if len(resp.Results) == 0 {
		return sqlexec.MetaDBResult{Error: "执行器没有返回结果"}, nil
	}
	return resp.Results[0], nil
}

func applyMetaColumns(side *openedSide, res sqlexec.MetaDBResult) {
	if res.Error != "" {
		side.notes = append(side.notes, side.which+"无法采集："+res.Error)
	}
	for _, table := range res.ColumnTables {
		if table.Table == "" || len(table.Columns) == 0 {
			continue
		}
		cols := make([]dbmig.CollectedColumn, 0, len(table.Columns))
		for _, c := range table.Columns {
			cols = append(cols, dbmig.CollectedColumn{Name: c.Name, Def: metaColDef(c)})
		}
		side.cols[strings.ToLower(table.Table)] = cols
		side.names = append(side.names, table.Table)
	}
}

func (h *MigrationHandler) ensurePATColumns(ctx context.Context, side *openedSide, buckets []dbmig.ShardBucket) error {
	if side == nil || !side.remote || side.exec == nil || side.inst == nil {
		return nil
	}
	var need []string
	for _, bucket := range buckets {
		for _, name := range []string{bucket.LeftRep, bucket.RightRep, bucket.LeftMin, bucket.LeftMax, bucket.RightMin, bucket.RightMax, bucket.Lookup} {
			name = strings.TrimSpace(name)
			if name == "" {
				continue
			}
			if _, ok := side.cols[strings.ToLower(name)]; ok {
				continue
			}
			need = append(need, name)
		}
	}
	need = cleanCompareFilters(need)
	if len(need) == 0 {
		return nil
	}
	plain, err := secret.Decrypt(h.Secret, side.inst.Password)
	if err != nil {
		return fmt.Errorf("%s解密实例密码失败", side.which)
	}
	host := strings.TrimSpace(side.inst.Host)
	if host == "" {
		host = strings.TrimSpace(side.inst.DomainName)
	}
	res, err := h.patMeta(ctx, side.exec, sqlexec.Target{
		InstanceID: side.inst.ID, InstanceName: side.inst.Name, Host: host, Port: side.inst.Port,
		Username: side.inst.Username, Password: plain, DBType: side.inst.DBType, Env: side.inst.IDC,
	}, side.dbName, side.schema, need)
	if err != nil {
		return sideMetaErr(side.which, err)
	}
	applyMetaColumns(side, res)
	return nil
}

func sideMetaErr(which string, err error) error {
	msg := strings.TrimPrefix(err.Error(), "执行器")
	return fmt.Errorf("%s执行器%s", which, msg)
}

func metaColDef(c sqlexec.MetaColumn) string {
	null := "null=false"
	if c.IsNullable != nil && *c.IsNullable {
		null = "null=true"
	}
	def := strings.TrimSpace(c.DataType)
	if def == "" {
		def = "unknown"
	}
	return def + " " + null
}

func (h *MigrationHandler) diffPATBucket(ctx context.Context, engine, schema string, left, right *openedSide, bucket dbmig.ShardBucket) dbmig.TableSchemaDiff {
	table := bucket.Prefix
	if table == "" {
		table = bucket.Lookup
	}
	switch {
	case len(bucket.Left) == 0 && len(bucket.Right) == 0:
		return dbmig.TableSchemaDiff{Table: table, Status: "differ", Message: "两侧均无法按基表找到该对象"}
	case len(bucket.Right) == 0:
		item := dbmig.TableSchemaDiff{Table: firstName(bucket.LeftRep, table), Status: "left_only", Message: "仅源端存在"}
		return item
	case len(bucket.Left) == 0:
		return dbmig.TableSchemaDiff{Table: firstName(bucket.RightRep, table), Status: "right_only", Message: "仅目标端存在"}
	}
	leftName := bucket.LeftRep
	rightName := bucket.RightRep
	if left.conn != nil && right.conn != nil {
		return dbmig.CompareNamedTables(ctx, left.conn, right.conn, engine, schema, schema, leftName, rightName)
	}
	notes := []string{}
	if left.remote || right.remote {
		notes = append(notes, "索引")
	}
	return dbmig.DiffCollectedColumns(leftName, sideColumns(ctx, left, engine, schema, leftName), sideColumns(ctx, right, engine, schema, rightName), notes)
}

func sideColumns(ctx context.Context, side *openedSide, engine, schema, table string) []dbmig.CollectedColumn {
	if side == nil || table == "" {
		return nil
	}
	if cols, ok := side.cols[strings.ToLower(table)]; ok {
		return cols
	}
	if side.conn == nil {
		return nil
	}
	cols, err := dbmig.CollectTableColumns(ctx, side.conn, engine, schema, table)
	if err != nil {
		side.notes = append(side.notes, table+"无法采集："+err.Error())
		return nil
	}
	side.cols[strings.ToLower(table)] = cols
	return cols
}

func (h *MigrationHandler) intraPAT(ctx context.Context, engine, schema string, left, right *openedSide, bucket dbmig.ShardBucket) string {
	var notes []string
	if n := intraOne(ctx, engine, schema, left, bucket.Prefix, bucket.LeftMin, bucket.LeftMax); n != "" {
		notes = append(notes, n)
	}
	if n := intraOne(ctx, engine, schema, right, bucket.Prefix, bucket.RightMin, bucket.RightMax); n != "" {
		notes = append(notes, n)
	}
	return strings.Join(notes, "；")
}

func intraOne(ctx context.Context, engine, schema string, side *openedSide, prefix, minName, maxName string) string {
	if side == nil || minName == "" || maxName == "" || strings.EqualFold(minName, maxName) {
		return ""
	}
	if side.conn == nil {
		diff := dbmig.DiffCollectedColumns(minName, side.cols[strings.ToLower(minName)], side.cols[strings.ToLower(maxName)], nil)
		return dbmig.IntraGroupNote(prefix, side.label, minName, maxName, diff.Status == "match")
	}
	diff := dbmig.CompareNamedTables(ctx, side.conn, side.conn, engine, schema, schema, minName, maxName)
	same := diff.Status == "match" || dbmig.SameDiffShape(nil, realDiffs(diff.Diffs))
	if diff.Status == "match" {
		same = true
	}
	return dbmig.IntraGroupNote(prefix, side.label, minName, maxName, same)
}

func realDiffs(items []dbmig.SchemaDiffItem) []dbmig.SchemaDiffItem {
	var out []dbmig.SchemaDiffItem
	for _, d := range items {
		if d.Kind == "uncollected" {
			continue
		}
		out = append(out, d)
	}
	return out
}

func firstName(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}
