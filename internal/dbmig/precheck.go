package dbmig

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"auto-dba/internal/store"
)

// openPrecheckDB 打开预检要核对的库。测试替换它，避免连真实库。
var openPrecheckDB = OpenInstance

func Precheck(ctx context.Context, st *store.DB, secretKey string, t *store.MigrationTask) []store.MigrationPrecheck {
	var items []store.MigrationPrecheck
	add := func(item, level, status, msg string) {
		items = append(items, store.MigrationPrecheck{Item: item, Level: level, Status: status, Message: msg})
	}
	engine := store.NormalizeDBType(t.DBType)
	if engine != "mysql" && engine != "postgres" && engine != "tidb" && engine != "oceanbase" {
		add("db_type", "required", "failed", "仅支持 MySQL / PostgreSQL（含 TiDB / OceanBase）")
		return items
	}
	if t.TransferMode == "oss" {
		if engine != "postgres" {
			add("transfer_mode", "required", "failed", "OSS 中转当前仅支持 PostgreSQL")
			return items
		}
		ossEnv := strings.TrimSpace(t.SourceEnv)
		if ossEnv == "" {
			ossEnv = strings.TrimSpace(t.Env)
		}
		if !st.ResolveMigrationOSSConfiguredInTenant(st.TenantOfInstance(t.SourceID), ossEnv) {
			add("transfer_mode", "required", "failed", "请先在配置中心为该环境配置 OSS 连接信息")
		} else {
			add("transfer_mode", "required", "passed", "OSS 中转")
		}
	}
	src, err := st.GetInstance(t.SourceID)
	if err != nil || src == nil {
		add("source_credential", "required", "failed", "源实例未登记")
		return items
	}
	src = WithDialHost(src, t.SourceHost)
	add("source_credential", "required", "passed", fmt.Sprintf("%s:%d", instHost(src), src.Port))
	tgt, err := st.GetInstance(t.TargetID)
	if err != nil || tgt == nil {
		add("target_credential", "required", "failed", "目标实例未登记")
		return items
	}
	tgt = WithDialHost(tgt, t.TargetHost)
	add("target_credential", "required", "passed", fmt.Sprintf("%s:%d", instHost(tgt), tgt.Port))

	srcDB, err := OpenInstance(ctx, src, secretKey, firstNonEmpty(t.SourceDB, defaultDB(engine)))
	if err != nil {
		// 源库名尚未存在时，退回默认库做实例级连通
		srcDB, err = OpenInstance(ctx, src, secretKey, defaultDB(engine))
	}
	if err != nil {
		add("source_connectivity", "required", "failed", err.Error())
	} else {
		defer srcDB.Close()
		ver := probeVersion(ctx, srcDB, engine)
		add("source_connectivity", "required", "passed", ver)
		if err := probeSelect(ctx, srcDB, engine); err != nil {
			add("source_privileges", "required", "failed", err.Error())
		} else {
			add("source_privileges", "required", "passed", "SELECT 可用")
		}
	}
	tgtDB, err := OpenInstance(ctx, tgt, secretKey, firstNonEmpty(t.TargetDB, defaultDB(engine)))
	if err != nil {
		tgtDB, err = OpenInstance(ctx, tgt, secretKey, defaultDB(engine))
	}
	if err != nil {
		add("target_connectivity", "required", "failed", err.Error())
	} else {
		defer tgtDB.Close()
		ver := probeVersion(ctx, tgtDB, engine)
		add("target_connectivity", "required", "passed", ver)
		if err := probeWrite(ctx, tgtDB, engine); err != nil {
			add("target_privileges", "required", "failed", err.Error())
		} else {
			add("target_privileges", "required", "passed", "临时表读写可用")
		}
	}
	var closedTargets map[string]struct{}
	if tgt != nil {
		var dbItems []store.MigrationPrecheck
		dbItems, closedTargets = targetDatabaseChecks(ctx, tgt, secretKey, selectedTargetDBs(t))
		items = append(items, dbItems...)
	}
	// 多库抽样：对已选库做 SELECT 1，避免只看首表
	sampleDBs := uniqueSampleDBs(t, 3)
	if src != nil && len(sampleDBs) > 0 {
		var failed []string
		for _, dbName := range sampleDBs {
			sdb, err := OpenInstance(ctx, src, secretKey, dbName)
			if err != nil {
				failed = append(failed, dbName+": "+err.Error())
				continue
			}
			if err := probeSelect(ctx, sdb, engine); err != nil {
				failed = append(failed, dbName+": "+err.Error())
			}
			sdb.Close()
		}
		if len(failed) > 0 {
			add("sample_databases", "required", "failed", strings.Join(failed, "; "))
		} else {
			add("sample_databases", "required", "passed", "抽样库 "+strings.Join(sampleDBs, ","))
		}
	}
	if srcDB != nil && tgtDB != nil {
		if engine == "postgres" {
			gaps, gerr := pgExtensionVersionGaps(ctx, srcDB, tgtDB)
			if gerr != nil {
				add("extension_version", "warning", "warning", gerr.Error())
			} else if len(gaps) > 0 {
				add("extension_version", "warning", "warning", "源端扩展版本更高："+strings.Join(gaps, "；"))
			}
		}
		if conflictTask, ok := taskForConflictCheck(t, closedTargets); ok {
			existing, existErr := existingTargetTables(ctx, tgt, secretKey, engine, conflictTask, tgtDB)
			switch {
			case existErr != "":
				add("object_conflict", "warning", "warning", existErr)
			case len(existing) == 0:
				add("object_conflict", "required", "passed", "冲突策略 "+t.ConflictStrategy)
			case t.SchemaStrategy == "no_init" || t.ConflictStrategy == "skip" || t.ConflictStrategy == "truncate":
				add("object_conflict", "warning", "warning", "目标端已有同名表 "+formatExistingTables(existing)+"，仍按当前冲突策略处理")
				add("object_conflict", "required", "passed", "冲突策略 "+t.ConflictStrategy)
			case t.ConflictStrategy == "drop_create":
				add("object_conflict", "required", "passed", "将删除目标表后从源端导入："+formatExistingTables(existing))
			default:
				add("object_conflict", "required", "failed", "目标端已有同名表 "+formatExistingTables(existing)+"。确认后将删除这些目标表，再从源端导入")
			}
		}
	}

	tableObjs := tableObjectsForPrecheck(t)
	if len(tableObjs) > 0 && src != nil && tgt != nil {
		appendSchemaPrechecks(ctx, &items, engine, src, tgt, secretKey, t, tableObjs, closedTargets)
	}
	return items
}

func tableObjectsForPrecheck(t *store.MigrationTask) []store.MigrationObject {
	var out []store.MigrationObject
	for _, o := range t.Objects {
		if strings.TrimSpace(o.SourceTable) == "" {
			continue
		}
		out = append(out, o)
	}
	return out
}

func appendSchemaPrechecks(ctx context.Context, items *[]store.MigrationPrecheck, engine string, src, tgt *store.Instance, secretKey string, t *store.MigrationTask, objs []store.MigrationObject, closed map[string]struct{}) {
	add := func(item, level, status, msg string) {
		*items = append(*items, store.MigrationPrecheck{Item: item, Level: level, Status: status, Message: msg})
	}
	addDetail := func(item, level, status, msg, detail string) {
		*items = append(*items, store.MigrationPrecheck{Item: item, Level: level, Status: status, Message: msg, Detail: detail})
	}

	if engine == "postgres" {
		if err := checkPGSourceTables(ctx, src, secretKey, objs); err != nil {
			add("source_tables", "required", "failed", err.Error())
		} else {
			add("source_tables", "required", "passed", "源表存在且可读取列信息")
		}
	}

	compared, skippedMissing, err := checkSchemaCompatibility(ctx, engine, src, tgt, secretKey, t, objs, closed)
	if err != nil {
		add("schema_compatibility", "required", "failed", err.Error())
	} else if compared || !skippedMissing {
		add("schema_compatibility", "required", "passed", "基础结构检查通过")
	}

	est := estimateSourceRows(ctx, engine, src, secretKey, objs)
	detail, _ := jsonMarshalCompact(est)
	addDetail("source_row_estimate", "info", "passed", "统计完成", detail)
}

func checkPGSourceTables(ctx context.Context, src *store.Instance, secretKey string, objs []store.MigrationObject) error {
	conns := map[string]*sql.DB{}
	defer func() {
		for _, db := range conns {
			_ = db.Close()
		}
	}()
	open := func(dbName string) (*sql.DB, error) {
		if db, ok := conns[dbName]; ok {
			return db, nil
		}
		db, err := OpenInstance(ctx, src, secretKey, dbName)
		if err != nil {
			return nil, err
		}
		conns[dbName] = db
		return db, nil
	}
	for _, o := range objs {
		dbName := firstNonEmpty(o.SourceDB)
		if dbName == "" {
			continue
		}
		db, err := open(dbName)
		if err != nil {
			return fmt.Errorf("源库 %s: %w", dbName, err)
		}
		ss := firstNonEmpty(o.SourceSchema, "public")
		cols, err := fetchPGColumnsInfo(ctx, db, ss, o.SourceTable)
		if err != nil {
			return fmt.Errorf("源表 %s.%s: %w", ss, o.SourceTable, err)
		}
		if len(cols) == 0 {
			return fmt.Errorf("源表 %s.%s 无可用列", ss, o.SourceTable)
		}
	}
	return nil
}

func checkSchemaCompatibility(ctx context.Context, engine string, src, tgt *store.Instance, secretKey string, t *store.MigrationTask, objs []store.MigrationObject, closed map[string]struct{}) (compared, skippedMissing bool, err error) {
	if strings.EqualFold(t.SchemaStrategy, "no_init") && strings.EqualFold(t.MigrationMode, "schema_only") {
		return false, false, nil
	}
	srcConns := map[string]*sql.DB{}
	tgtConns := map[string]*sql.DB{}
	defer func() {
		for _, db := range srcConns {
			_ = db.Close()
		}
		for _, db := range tgtConns {
			_ = db.Close()
		}
	}()
	openSrc := func(dbName string) (*sql.DB, error) {
		if db, ok := srcConns[dbName]; ok {
			return db, nil
		}
		db, err := OpenInstance(ctx, src, secretKey, dbName)
		if err != nil {
			return nil, err
		}
		srcConns[dbName] = db
		return db, nil
	}
	openTgt := func(dbName string) (*sql.DB, error) {
		if db, ok := tgtConns[dbName]; ok {
			return db, nil
		}
		db, err := openPrecheckDB(ctx, tgt, secretKey, dbName)
		if err != nil {
			return nil, err
		}
		tgtConns[dbName] = db
		return db, nil
	}

	for _, o := range objs {
		srcDBName := firstNonEmpty(o.SourceDB, t.SourceDB)
		tgtDBName := firstNonEmpty(o.TargetDB, t.TargetDB, o.SourceDB)
		tgtTable := firstNonEmpty(o.TargetTable, o.SourceTable)
		ss := firstNonEmpty(o.SourceSchema, "public")
		ts := firstNonEmpty(o.TargetSchema, o.SourceSchema, "public")
		if srcDBName == "" || tgtDBName == "" || o.SourceTable == "" {
			continue
		}
		if _, skip := closed[strings.ToLower(tgtDBName)]; skip {
			skippedMissing = true
			continue
		}
		tgtDB, err := openTgt(tgtDBName)
		if err != nil {
			if databaseMissing(err) {
				skippedMissing = true
				continue
			}
			return false, skippedMissing, fmt.Errorf("目标库 %s: %w", tgtDBName, err)
		}
		compared = true
		exists, err := tableExists(ctx, tgtDB, engine, ts, tgtTable)
		if err != nil {
			return false, skippedMissing, err
		}
		if !exists {
			// 结构初始化会建表，目标尚不存在时跳过比对
			if strings.EqualFold(t.SchemaStrategy, "init") || t.SchemaStrategy == "" {
				continue
			}
			continue
		}

		srcDB, err := openSrc(srcDBName)
		if err != nil {
			return false, skippedMissing, fmt.Errorf("源库 %s: %w", srcDBName, err)
		}

		if engine == "postgres" {
			srcSch, err := fetchPGTableSchemaInfo(ctx, srcDB, ss, o.SourceTable)
			if err != nil {
				return false, skippedMissing, fmt.Errorf("源表 %s: %w", o.SourceTable, err)
			}
			tgtSch, err := fetchPGTableSchemaInfo(ctx, tgtDB, ts, tgtTable)
			if err != nil {
				return false, skippedMissing, fmt.Errorf("目标表 %s: %w", tgtTable, err)
			}
			skipAM := olderTargetSkipAMs(ctx, srcDB, tgtDB)
			if err := comparePGTableSchemaInfoSkip(srcSch, tgtSch, o.SourceTable, skipAM); err != nil {
				return false, skippedMissing, err
			}
			continue
		}

		srcCols, err := listTableColumns(ctx, srcDB, engine, ss, o.SourceTable)
		if err != nil {
			return false, skippedMissing, fmt.Errorf("源表 %s: %w", o.SourceTable, err)
		}
		tgtCols, err := listTableColumns(ctx, tgtDB, engine, ts, tgtTable)
		if err != nil {
			return false, skippedMissing, fmt.Errorf("目标表 %s: %w", tgtTable, err)
		}
		if srcCols != tgtCols {
			return false, skippedMissing, fmt.Errorf("表 %s 列不一致", o.SourceTable)
		}
	}
	return compared, skippedMissing, nil
}

func estimateSourceRows(ctx context.Context, engine string, src *store.Instance, secretKey string, objs []store.MigrationObject) map[string]int64 {
	out := map[string]int64{}
	conns := map[string]*sql.DB{}
	defer func() {
		for _, db := range conns {
			_ = db.Close()
		}
	}()
	for _, o := range objs {
		dbName := firstNonEmpty(o.SourceDB)
		if dbName == "" || o.SourceTable == "" {
			continue
		}
		db, ok := conns[dbName]
		if !ok {
			opened, err := OpenInstance(ctx, src, secretKey, dbName)
			if err != nil {
				continue
			}
			conns[dbName] = opened
			db = opened
		}
		ss := firstNonEmpty(o.SourceSchema, "public")
		key := dbName + "." + ss + "." + o.SourceTable
		var n int64
		if err := countTableRows(ctx, db, engine, ss, o.SourceTable, &n); err != nil {
			continue
		}
		out[key] = n
	}
	return out
}

func jsonMarshalCompact(v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func uniqueSampleDBs(t *store.MigrationTask, n int) []string {
	seen := map[string]struct{}{}
	var out []string
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		if _, ok := seen[s]; ok {
			return
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	for _, o := range t.Objects {
		add(o.SourceDB)
		if len(out) >= n {
			return out
		}
	}
	add(t.SourceDB)
	if len(out) > n {
		return out[:n]
	}
	return out
}

// databaseMissing 只认库本身不存在。表或列不存在不是缺库。
func databaseMissing(err error) bool {
	if err == nil {
		return false
	}
	m := strings.ToLower(err.Error())
	if strings.Contains(m, "relation") {
		return false
	}
	if strings.Contains(m, "3d000") || strings.Contains(m, "unknown database") {
		return strings.Contains(m, "database")
	}
	if strings.Contains(m, "1049") && strings.Contains(m, "database") {
		return true
	}
	return strings.Contains(m, "database") && (strings.Contains(m, "does not exist") || strings.Contains(m, "doesn't exist"))
}

func selectedTargetDBs(t *store.MigrationTask) []string {
	if t == nil {
		return nil
	}
	seen := map[string]struct{}{}
	var out []string
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		key := strings.ToLower(s)
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		out = append(out, s)
	}
	for _, o := range t.Objects {
		add(firstNonEmpty(o.TargetDB, t.TargetDB, o.SourceDB))
	}
	if len(out) == 0 {
		add(t.TargetDB)
	}
	return out
}

func targetDatabaseChecks(ctx context.Context, tgt *store.Instance, secretKey string, names []string) ([]store.MigrationPrecheck, map[string]struct{}) {
	closed := map[string]struct{}{}
	if tgt == nil || len(names) == 0 {
		return nil, closed
	}
	var missing, other []string
	for _, name := range names {
		db, err := openPrecheckDB(ctx, tgt, secretKey, name)
		if err != nil {
			closed[strings.ToLower(name)] = struct{}{}
			if databaseMissing(err) {
				missing = append(missing, name)
			} else {
				other = append(other, name+": "+err.Error())
			}
			continue
		}
		if db != nil {
			_ = db.Close()
		}
	}
	item := store.MigrationPrecheck{Item: "target_database", Level: "required"}
	switch {
	case len(missing) > 0:
		item.Status = "failed"
		item.Message = "目标库 " + strings.Join(missing, "、") + " 不存在"
		if len(other) > 0 {
			item.Message += "；" + strings.Join(other, "；")
		}
	case len(other) > 0:
		item.Status = "failed"
		item.Message = strings.Join(other, "；")
	default:
		item.Status = "passed"
		item.Message = "目标库 " + strings.Join(names, "、")
	}
	return []store.MigrationPrecheck{item}, closed
}

// taskForConflictCheck 缺库时不用默认库连接判断同名表。全部目标库都打不开则跳过冲突检查。
func taskForConflictCheck(t *store.MigrationTask, closed map[string]struct{}) (*store.MigrationTask, bool) {
	if t == nil || len(closed) == 0 {
		return t, true
	}
	if len(t.Objects) == 0 {
		name := strings.ToLower(strings.TrimSpace(t.TargetDB))
		if _, skip := closed[name]; skip {
			return nil, false
		}
		return t, true
	}
	var keep []store.MigrationObject
	for _, o := range t.Objects {
		name := strings.ToLower(firstNonEmpty(o.TargetDB, t.TargetDB, o.SourceDB))
		if _, skip := closed[name]; skip {
			continue
		}
		keep = append(keep, o)
	}
	if len(keep) == 0 {
		return nil, false
	}
	cp := *t
	cp.Objects = keep
	return &cp, true
}

func PrecheckPassed(items []store.MigrationPrecheck) bool {
	for _, it := range items {
		if it.Level == "required" && it.Status == "failed" {
			return false
		}
	}
	return len(items) > 0
}

func probeVersion(ctx context.Context, db *sql.DB, engine string) string {
	var v string
	q := "SELECT VERSION()"
	if store.NormalizeDBType(engine) == "postgres" {
		q = "SHOW server_version"
	}
	_ = db.QueryRowContext(ctx, q).Scan(&v)
	if v == "" {
		return "已连接"
	}
	return v
}

func probeSelect(ctx context.Context, db *sql.DB, engine string) error {
	q := "SELECT 1"
	if store.NormalizeDBType(engine) == "postgres" {
		q = "SELECT 1"
	}
	var n int
	return db.QueryRowContext(ctx, q).Scan(&n)
}

func probeWrite(ctx context.Context, db *sql.DB, engine string) error {
	name := "_auto_dba_mig_probe"
	if store.NormalizeDBType(engine) == "postgres" {
		if _, err := db.ExecContext(ctx, `CREATE TEMP TABLE `+quoteIdent(engine, name)+` (id int)`); err != nil {
			return err
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO `+quoteIdent(engine, name)+` VALUES (1)`); err != nil {
			return err
		}
		_, err := db.ExecContext(ctx, `DROP TABLE `+quoteIdent(engine, name))
		return err
	}
	if _, err := db.ExecContext(ctx, "CREATE TEMPORARY TABLE `"+name+"` (id int)"); err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO `"+name+"` VALUES (1)"); err != nil {
		return err
	}
	_, err := db.ExecContext(ctx, "DROP TEMPORARY TABLE `"+name+"`")
	return err
}

func tableExists(ctx context.Context, db *sql.DB, engine, schema, table string) (bool, error) {
	if table == "" {
		return false, nil
	}
	var n int
	if store.NormalizeDBType(engine) == "postgres" {
		if schema == "" {
			schema = "public"
		}
		err := db.QueryRowContext(ctx, `SELECT COUNT(1) FROM information_schema.tables WHERE table_schema=$1 AND table_name=$2`, schema, table).Scan(&n)
		return n > 0, err
	}
	err := db.QueryRowContext(ctx, `SELECT COUNT(1) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name=?`, table).Scan(&n)
	return n > 0, err
}

func firstNonEmpty(vals ...string) string {
	for _, a := range vals {
		if strings.TrimSpace(a) != "" {
			return a
		}
	}
	return ""
}

func firstSchema(engine string, t *store.MigrationTask) string {
	if len(t.Objects) > 0 {
		return t.Objects[0].SourceSchema
	}
	if store.NormalizeDBType(engine) == "postgres" {
		return "public"
	}
	return ""
}

func firstTableHint(t *store.MigrationTask) string {
	if len(t.Objects) > 0 {
		return t.Objects[0].TargetTable
	}
	return ""
}

func existingTargetTables(ctx context.Context, tgt *store.Instance, secretKey, engine string, t *store.MigrationTask, tgtDB *sql.DB) ([]string, string) {
	var existing []string
	seenDB := map[string]*sql.DB{}
	defer func() {
		base := firstNonEmpty(t.TargetDB, defaultDB(engine))
		for name, db := range seenDB {
			if name != base && db != nil {
				db.Close()
			}
		}
	}()
	objs := t.Objects
	if len(objs) == 0 && strings.TrimSpace(t.SourceDB) != "" {
		objs = []store.MigrationObject{{
			TargetDB:     t.TargetDB,
			TargetSchema: firstSchema(engine, t),
			TargetTable:  firstTableHint(t),
		}}
	}
	for _, o := range objs {
		table := firstNonEmpty(o.TargetTable, o.SourceTable)
		if table == "" {
			continue
		}
		tdb := firstNonEmpty(o.TargetDB, t.TargetDB)
		checkDB := tgtDB
		if tdb != "" && tdb != firstNonEmpty(t.TargetDB, defaultDB(engine)) {
			opened := seenDB[tdb]
			if opened == nil {
				var err error
				opened, err = OpenInstance(ctx, tgt, secretKey, tdb)
				if err != nil {
					return existing, tdb + ": " + err.Error()
				}
				seenDB[tdb] = opened
			}
			checkDB = opened
		}
		schema := firstNonEmpty(o.TargetSchema, o.SourceSchema)
		exist, err := tableExists(ctx, checkDB, engine, schema, table)
		if err != nil {
			return existing, err.Error()
		}
		if exist {
			label := table
			if schema != "" {
				label = schema + "." + table
			}
			if tdb != "" {
				label = tdb + "." + label
			}
			existing = append(existing, label)
		}
	}
	return existing, ""
}

func formatExistingTables(names []string) string {
	const maxShow = 30
	if len(names) <= maxShow {
		return strings.Join(names, "、")
	}
	return strings.Join(names[:maxShow], "、") + fmt.Sprintf(" 等 %d 张", len(names))
}

func pgExtensionVersionGaps(ctx context.Context, src, tgt *sql.DB) ([]string, error) {
	rows, err := src.QueryContext(ctx, `SELECT extname FROM pg_extension ORDER BY 1`)
	if err != nil {
		return nil, fmt.Errorf("读取源库扩展失败: %w", err)
	}
	defer rows.Close()
	var gaps []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		if strings.EqualFold(name, "plpgsql") {
			continue
		}
		srcVer, err := pgExtensionVersion(ctx, src, name)
		if err != nil {
			return nil, err
		}
		tgtVer, err := pgExtensionVersion(ctx, tgt, name)
		if err != nil {
			return nil, err
		}
		if tgtVer == "" || !extVersionLess(tgtVer, srcVer) {
			continue
		}
		gaps = append(gaps, fmt.Sprintf("%s 源 %s 目标 %s", name, extVersionLabel(srcVer), extVersionLabel(tgtVer)))
	}
	return gaps, rows.Err()
}
