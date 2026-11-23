package cdc

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"auto-dba/internal/dbmig"
	"auto-dba/internal/store"
)

type alterSchemaItem struct {
	TargetTable  string             `json:"target_table"`
	SourceTables []string           `json:"source_tables"`
	Columns      []SchemaDiffColumn `json:"columns"`
}

func (o *Orchestrator) parentTask(t *store.CDCTask) (*store.CDCTask, error) {
	if t == nil || strings.TrimSpace(t.ParentID) == "" {
		return nil, fmt.Errorf("缺少 parent_id")
	}
	parent, err := o.Store.GetCDC(t.ParentID)
	if err != nil || parent == nil {
		return nil, fmt.Errorf("父任务不存在")
	}
	return parent, nil
}

func (o *Orchestrator) applyAddTable(ctx context.Context, t *store.CDCTask, fromStep string) error {
	parent, err := o.parentTask(t)
	if err != nil {
		return err
	}
	if !cdcTaskApproved(t) {
		return fmt.Errorf("CDC 任务须审批通过后才能执行")
	}
	extra := parseTaskExtra(t.Description)
	parentExtra := parseTaskExtra(parent.Description)
	inheritParentCDCNames(extra, parentExtra)
	tables := splitCSV(extra["tables"])
	if len(tables) == 0 {
		return fmt.Errorf("未指定新增表")
	}
	_ = o.Store.UpdateCDCStatus(t.ID, store.StatusRunning, t.ApprovalStatus)
	o.appendLog(t, "INFO", "orchestrate", "add_table 开始")
	o.canonicalizeAddTableMappings(ctx, t, parent, extra, parentExtra)

	fromStep = strings.ToLower(strings.TrimSpace(fromStep))
	if extra["error_step"] != "" && fromStep == "" {
		fromStep = extra["error_step"]
	}
	runPG := fromStep == "" || fromStep == "pg"
	runDz := fromStep == "" || fromStep == "pg" || fromStep == "debezium" || fromStep == "kafka"
	runSR := fromStep == "" || fromStep == "pg" || fromStep == "debezium" || fromStep == "kafka" || fromStep == "starrocks"

	if runPG {
		if err := o.stepAddTablePG(ctx, t, parent, extra, parentExtra, tables); err != nil {
			extra["error_step"] = "pg"
			o.appendLog(t, "ERROR", "pg", err.Error())
			o.saveExtra(t, extra)
			_ = o.Store.UpdateCDCStatus(t.ID, store.StatusFailed, t.ApprovalStatus)
			return err
		}
		o.appendLog(t, "INFO", "pg", "ALTER PUBLICATION ADD 完成；已对本次加入的表设置 REPLICA IDENTITY FULL")
	}
	if fromStep == "" || fromStep == "pg" || fromStep == "kafka" {
		merged := map[string]string{}
		for k, v := range parentExtra {
			merged[k] = v
		}
		for k, v := range extra {
			if strings.TrimSpace(v) != "" {
				merged[k] = v
			}
		}
		inheritParentCDCNames(merged, parentExtra)
		if err := o.stepKafka(ctx, t, merged, ParseMappingsJSON(parentExtra["mappings"])...); err != nil {
			extra["error_step"] = "kafka"
			o.appendLog(t, "ERROR", "kafka", err.Error())
			o.saveExtra(t, extra)
			_ = o.Store.UpdateCDCStatus(t.ID, store.StatusFailed, t.ApprovalStatus)
			return err
		}
	}
	if runDz {
		if err := o.stepAddTableDebezium(ctx, t, parent, extra, parentExtra, tables); err != nil {
			extra["error_step"] = "debezium"
			o.appendLog(t, "ERROR", "debezium", err.Error())
			o.saveExtra(t, extra)
			_ = o.Store.UpdateCDCStatus(t.ID, store.StatusFailed, t.ApprovalStatus)
			return err
		}
		o.appendLog(t, "INFO", "debezium", "connector include.list 已合并")
	}
	if runSR && extra["auto_create_table"] != "false" && strings.TrimSpace(t.TargetID) != "" {
		parentMaps := ParseMappingsJSON(parentExtra["mappings"])
		addMaps := ParseMappingsJSON(extra["mappings"])
		provisionMaps, reused := splitAddTableMapsForProvision(addMaps, parentMaps, tables)
		for _, tgt := range reused {
			o.appendLog(t, "INFO", "starrocks", "shard extension: skip SR/RL for existing target "+tgt)
		}
		if len(provisionMaps) == 0 && len(reused) > 0 {
			o.appendLog(t, "INFO", "starrocks", "全部为分表扩展复用，跳过 StarRocks 建表/RL")
		} else if len(provisionMaps) > 0 || len(addMaps) == 0 {
			previewTask := *t
			if len(provisionMaps) > 0 {
				previewExtra := parseTaskExtra(t.Description)
				if b, merr := json.Marshal(provisionMaps); merr == nil {
					previewExtra["mappings"] = string(b)
				}
				var provTables []string
				for _, m := range provisionMaps {
					provTables = append(provTables, m.SourceTables...)
					if tt := strings.TrimSpace(m.TargetTable); tt != "" {
						provTables = append(provTables, tt)
					}
				}
				if len(provTables) > 0 {
					previewExtra["tables"] = strings.Join(uniqueFoldPreserve(provTables), ",")
				}
				text, _ := splitCDCDesc(t.Description)
				b, _ := json.Marshal(previewExtra)
				previewTask.Description = strings.TrimSpace(text + "\n-- auto-dba-cdc:" + string(b))
			}
			sqlText, err := PreviewTargetSQL(ctx, o.Store, o.Secret, &previewTask)
			if err != nil {
				o.appendLog(t, "WARN", "starrocks", "预览目标 SQL 失败: "+err.Error())
			} else if o.Cfg.Enabled {
				if err := o.applyTargetSQL(ctx, t, sqlText); err != nil {
					extra["error_step"] = "starrocks"
					o.appendLog(t, "ERROR", "starrocks", err.Error())
					o.saveExtra(t, extra)
					_ = o.Store.UpdateCDCStatus(t.ID, store.StatusFailed, t.ApprovalStatus)
					return err
				}
			}
		}
	}
	if fromStep == "" || fromStep == "pg" || fromStep == "kafka" || fromStep == "debezium" || fromStep == "starrocks" || fromStep == "snapshot" {
		if err := o.stepExecuteSnapshot(ctx, t, parent, extra, parentExtra); err != nil {
			extra["error_step"] = "snapshot"
			o.appendLog(t, "ERROR", "debezium", err.Error())
			o.saveExtra(t, extra)
			_ = o.Store.UpdateCDCStatus(t.ID, store.StatusFailed, t.ApprovalStatus)
			return err
		}
	}
	mergeTablesIntoParent(parent, parentExtra, tables, extra["mappings"])
	o.saveExtra(parent, parentExtra)
	delete(extra, "error_step")
	extra["pipeline_status"] = "running"
	o.saveExtra(t, extra)
	_ = o.Store.UpdateCDCStatus(t.ID, store.StatusRunning, t.ApprovalStatus)
	return nil
}

// canonicalizeAddTableMappings 执行前兜底：会被父任务分表路由改写的单表并入分表组并写回子任务。
func (o *Orchestrator) canonicalizeAddTableMappings(ctx context.Context, t, parent *store.CDCTask, extra, parentExtra map[string]string) {
	addMaps := ParseMappingsJSON(extra["mappings"])
	if len(addMaps) == 0 {
		return
	}
	routers := o.TaskTopicRouters(ctx, parent, parentExtra, ParseMappingsJSON(parentExtra["mappings"]))
	schema := defaultStr(parentExtra["source_schema"], defaultStr(extra["source_schema"], "public"))
	_, _, _, prefix := childPipelineNames(extra, parentExtra)
	next, merged := CanonicalizeAddTableMappings(addMaps, routers, prefix, schema)
	if len(merged) == 0 {
		return
	}
	b, err := json.Marshal(next)
	if err != nil {
		return
	}
	extra["mappings"] = string(b)
	o.saveExtra(t, extra)
	o.appendLog(t, "INFO", "orchestrate", fmt.Sprintf("%d 张表匹配已有分表路由，已并入分表组: %s", len(merged), JoinSample(merged, 30)))
}

func (o *Orchestrator) stepAddTablePG(ctx context.Context, t, parent *store.CDCTask, extra, parentExtra map[string]string, tables []string) error {
	inst, err := o.Store.GetInstance(parent.SourceID)
	if err != nil || inst == nil {
		return fmt.Errorf("源端实例不存在")
	}
	inst = TaskSourceInstance(inst, parentExtra)
	schema := defaultStr(parentExtra["source_schema"], defaultStr(extra["source_schema"], "public"))
	pub, slot, connector, _ := childPipelineNames(extra, parentExtra)
	bindings := ResolveOrBuildShardBindings(parentExtra, parent.SourceDB, pub, slot, connector)
	if len(bindings) == 0 {
		bindings = []ShardDbBinding{{DbName: parent.SourceDB, PublicationName: pub, SlotName: slot, ConnectorName: connector}}
	}
	maps := ParseMappingsJSON(extra["mappings"])
	if err := ValidateMappingShardScopes(maps, ResolveShardDBs(parentExtra, parent.SourceDB)); err != nil {
		return err
	}
	signalTable := ResolveSignalTable(parentExtra)
	return runShardStepsSerial(len(bindings), func(i int) error {
		b := bindings[i]
		dbTables := TablesForShardDB(maps, tables, b.DbName)
		if len(dbTables) == 0 {
			return nil
		}
		riTables, err := o.ensurePublicationAndSlot(ctx, inst, b.DbName, schema, b.PublicationName, b.SlotName, dbTables, true)
		if err != nil {
			return fmt.Errorf("分库 %s: %w", b.DbName, err)
		}
		if err := o.ensureSignalOnDB(ctx, inst, b.DbName, b.PublicationName, signalTable); err != nil {
			return fmt.Errorf("分库 %s signal: %w", b.DbName, err)
		}
		msg := "ADD TABLE db=" + b.DbName + " pub=" + b.PublicationName
		if len(riTables) > 0 {
			msg += " REPLICA IDENTITY FULL=" + JoinSample(riTables, 20)
		} else {
			msg += "（表已在 publication，跳过）"
		}
		o.appendLog(t, "INFO", "pg", msg)
		return nil
	})
}

func (o *Orchestrator) stepExecuteSnapshot(ctx context.Context, t, parent *store.CDCTask, extra, parentExtra map[string]string) error {
	maps := SnapshotMappingsForAddTable(t.TaskType, extra)
	if len(maps) == 0 {
		o.appendLog(t, "INFO", "debezium", "无 initialization 映射，跳过 execute-snapshot")
		return nil
	}
	signalID := strings.TrimSpace(t.ID)
	if extra["snapshot_signal_id"] == signalID {
		o.appendLog(t, "INFO", "debezium", "snapshot signal already sent (id="+signalID+")")
		return nil
	}
	schema := defaultStr(parentExtra["source_schema"], defaultStr(extra["source_schema"], "public"))
	signalTable := ResolveSignalTable(parentExtra)
	inst, err := o.Store.GetInstance(parent.SourceID)
	if err != nil || inst == nil {
		return fmt.Errorf("源端实例不存在")
	}
	inst = TaskSourceInstance(inst, parentExtra)
	pub, slot, connector, _ := childPipelineNames(extra, parentExtra)
	bindings := ResolveOrBuildShardBindings(parentExtra, parent.SourceDB, pub, slot, connector)
	if len(bindings) == 0 {
		bindings = []ShardDbBinding{{DbName: parent.SourceDB, PublicationName: pub}}
	}
	wrote := false
	for _, b := range bindings {
		dbMaps := make([]TableMapping, 0, len(maps))
		for _, m := range maps {
			if MappingAppliesToDB(m, b.DbName) {
				dbMaps = append(dbMaps, m)
			}
		}
		collections := BuildSnapshotDataCollections(schema, dbMaps)
		if len(collections) == 0 {
			continue
		}
		dataJSON, merr := json.Marshal(map[string][]string{"data-collections": collections})
		if merr != nil {
			return fmt.Errorf("marshal snapshot data-collections: %w", merr)
		}
		db, oerr := dbmig.OpenInstance(ctx, inst, o.Secret, b.DbName)
		if oerr != nil {
			return fmt.Errorf("connect db %s for snapshot signal: %w", b.DbName, oerr)
		}
		if _, serr := EnsureDebeziumSignalTableInPublication(ctx, db, defaultStr(b.PublicationName, pub), signalTable); serr != nil {
			db.Close()
			return fmt.Errorf("db %s ensure signal: %w", b.DbName, serr)
		}
		if err := InsertDebeziumSnapshotSignal(ctx, db, signalTable, signalID, string(dataJSON)); err != nil {
			db.Close()
			return fmt.Errorf("db %s insert debezium_signal: %w", b.DbName, err)
		}
		db.Close()
		o.appendLog(t, "INFO", "debezium", fmt.Sprintf("execute-snapshot written: db=%s table=%s id=%s collections=%v", b.DbName, signalTable, signalID, collections))
		wrote = true
	}
	if !wrote {
		o.appendLog(t, "INFO", "debezium", "initialization 映射在各分库无源表，跳过 execute-snapshot")
		return nil
	}
	extra["snapshot_signal_id"] = signalID
	return nil
}

func (o *Orchestrator) stepAddTableDebezium(ctx context.Context, t, parent *store.CDCTask, extra, parentExtra map[string]string, tables []string) error {
	schema := defaultStr(parentExtra["source_schema"], defaultStr(extra["source_schema"], "public"))
	pub, slot, connector, _ := childPipelineNames(extra, parentExtra)
	bindings := ResolveOrBuildShardBindings(parentExtra, parent.SourceDB, pub, slot, connector)
	if len(bindings) == 0 {
		bindings = []ShardDbBinding{{DbName: parent.SourceDB, PublicationName: pub, SlotName: slot, ConnectorName: connector}}
	}
	maps := ParseMappingsJSON(extra["mappings"])
	for _, b := range bindings {
		name := defaultStr(b.ConnectorName, connector)
		base := o.persistConnectBase(parentExtra)
		if name == "" || base == "" {
			o.appendLog(t, "INFO", "debezium", "跳过 connector 更新 name="+name)
			continue
		}
		dbMaps := make([]TableMapping, 0, len(maps))
		for _, m := range maps {
			if MappingAppliesToDB(m, b.DbName) {
				dbMaps = append(dbMaps, m)
			}
		}
		dbTables := TablesForShardDB(maps, tables, b.DbName)
		if len(dbMaps) == 0 && len(dbTables) == 0 {
			o.appendLog(t, "INFO", "debezium", fmt.Sprintf("分库 %s 无映射表，跳过 connector=%s", b.DbName, name))
			continue
		}
		cfg, err := o.ConnectorConfig(ctx, parentExtra, name)
		if err != nil {
			return fmt.Errorf("读取 connector %s: %w", name, err)
		}
		if cfg == nil {
			cfg = CurrentConfigFromExtra(parentExtra)
		}
		before := cloneStringMap(cfg)
		changed := MergeAddTableConnectorConfig(cfg, schema, dbTables, dbMaps)
		if !changed {
			o.appendLog(t, "INFO", "debezium", fmt.Sprintf("include.list/transforms 无变化，跳过 PUT db=%s connector=%s", b.DbName, name))
			continue
		}
		if err := o.PutConnectorConfig(ctx, parentExtra, name, cfg); err != nil {
			return err
		}
		addedInclude, shardRouters := describeAddTableConnectorDelta(before, cfg, dbMaps)
		msg := fmt.Sprintf("db=%s connector=%s 新增 include=%s 分表路由=%s",
			b.DbName, name, JoinSample(addedInclude, 20), JoinSample(shardRouters, 20))
		o.appendLogFull(t, "", "INFO", "debezium", msg, MarshalConfigMap(cfg), "")
		if o.Store != nil {
			_, _ = SaveConnectorConfigVersionIfChanged(o.Store, VersionTaskID(t), before, VersionSourceAddTable, "", "")
		}
		o.restartConnectorBestEffort(ctx, t, parentExtra, name)
	}
	return nil
}

// describeAddTableConnectorDelta 汇总本次相对 before 新增的 include 项，以及映射中的分表路由逻辑名。
func describeAddTableConnectorDelta(before, after map[string]string, maps []TableMapping) (addedInclude, shardRouters []string) {
	beforeSet := map[string]struct{}{}
	for _, t := range SplitTableIncludeList(before["table.include.list"]) {
		beforeSet[strings.ToLower(t)] = struct{}{}
	}
	for _, t := range SplitTableIncludeList(after["table.include.list"]) {
		if _, ok := beforeSet[strings.ToLower(t)]; ok {
			continue
		}
		addedInclude = append(addedInclude, t)
	}
	_, shards := SplitMappings(maps, nil)
	seen := map[string]struct{}{}
	for _, sg := range shards {
		n := sanitizeIdent(sg.LogicalName)
		if n == "" {
			continue
		}
		if _, ok := seen[n]; ok {
			continue
		}
		seen[n] = struct{}{}
		shardRouters = append(shardRouters, n)
	}
	return addedInclude, shardRouters
}

// restartConnectorBestEffort 用于 PUT config 之后：Connect 已因 task config 变化重建 Task，这里失败只告警。
func (o *Orchestrator) restartConnectorBestEffort(ctx context.Context, t *store.CDCTask, extra map[string]string, name string) {
	_ = o.RestartConnectorTasks(ctx, t, extra, []string{name})
}

// RestartConnectorTasks 连同 Task 一起重启，使新配置进到正在跑的复制连接。
// 不改任务状态，也不重跑编排。单个失败记告警并继续，返回第一个错误。
func (o *Orchestrator) RestartConnectorTasks(ctx context.Context, t *store.CDCTask, extra map[string]string, names []string) error {
	if o == nil {
		return fmt.Errorf("编排器未就绪")
	}
	base := o.ResolveConnectBase(extra)
	if base == "" {
		return fmt.Errorf("未配置 Connect 地址")
	}
	var first error
	seen := map[string]struct{}{}
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		if err := connectRestartConnectorAndTasks(ctx, base, name); err != nil {
			o.appendLog(t, "WARN", "debezium", "重启 connector "+name+" 失败："+err.Error())
			if first == nil {
				first = fmt.Errorf("重启 %s: %w", name, err)
			}
			continue
		}
		o.appendLog(t, "INFO", "debezium", "已重启 connector 及其 task："+name)
	}
	if len(seen) == 0 {
		return fmt.Errorf("没有可重启的 Connector")
	}
	return first
}

func (o *Orchestrator) applyAlterSchema(ctx context.Context, t *store.CDCTask) error {
	parent, err := o.parentTask(t)
	if err != nil {
		return err
	}
	extra := parseTaskExtra(t.Description)
	if extra["alter_schema_exec_mode"] == "sql_only" {
		o.appendLog(t, "INFO", "starrocks", "仅生成 SQL，跳过自动执行")
		_ = o.Store.UpdateCDCStatus(t.ID, store.StatusRunning, t.ApprovalStatus)
		return nil
	}
	items := parseAlterSchemaItems(extra)
	if len(items) == 0 {
		return fmt.Errorf("未指定待加列")
	}
	targetID := defaultStr(t.TargetID, parent.TargetID)
	targetDB := defaultStr(t.TargetDB, parent.TargetDB)
	if targetID == "" || targetDB == "" {
		return fmt.Errorf("目标端未配置，无法自动执行 ALTER")
	}
	inst, err := o.Store.GetInstance(targetID)
	if err != nil || inst == nil {
		return fmt.Errorf("目标实例不存在")
	}
	inst = TaskTargetInstance(inst, TaskTargetExtra(o.Store, parent, parseTaskExtra(parent.Description)))
	db, err := dbmig.OpenInstance(ctx, inst, o.Secret, targetDB)
	if err != nil {
		return fmt.Errorf("连接目标端失败: %w", err)
	}
	defer db.Close()
	_ = o.Store.UpdateCDCStatus(t.ID, store.StatusRunning, t.ApprovalStatus)
	fail := func(sqls []string, err error) error {
		if len(sqls) > 0 {
			extra["target_sql"] = strings.Join(sqls, "\n")
		}
		extra["error_step"] = "starrocks"
		o.appendLog(t, "ERROR", "starrocks", err.Error())
		o.saveExtra(t, extra)
		_ = o.Store.UpdateCDCStatus(t.ID, store.StatusFailed, t.ApprovalStatus)
		return err
	}
	waitCols := map[string][]string{}
	for _, item := range items {
		key := strings.ToLower(item.TargetTable)
		for _, c := range selectedAlterColumns(item.Columns) {
			waitCols[key] = append(waitCols[key], c.Name)
		}
	}
	// ALTER 之后必须确认加列完成，才能动 Routine Load；确认不了任务即失败，重试时从 ALTER（列已存在跳过）接着等。
	wait := func(table string) error {
		o.appendLog(t, "INFO", "starrocks", fmt.Sprintf("等待 StarRocks 表 %s 加列完成（最长 %s）", table, SRAlterWaitTimeout))
		if err := WaitSRAlterReady(ctx, db, targetDB, table, waitCols[strings.ToLower(table)], SRAlterWaitTimeout); err != nil {
			return err
		}
		o.appendLog(t, "INFO", "starrocks", "StarRocks 表 "+table+" 加列已完成")
		return nil
	}
	if override := strings.TrimSpace(extra["alter_schema_sql_override"]); override != "" {
		o.appendLog(t, "INFO", "starrocks", "按提交时修改过的迁移 SQL 执行（先 ALTER 并确认完成，再处理 Routine Load）")
		done, err := execAlterOverride(ctx, db, targetDB, override, func(level, msg string) {
			o.appendLog(t, level, "starrocks", msg)
		}, wait)
		if err != nil {
			return fail(done, err)
		}
		extra["target_sql"] = strings.Join(done, "\n")
		delete(extra, "error_step")
		o.saveExtra(t, extra)
		_ = o.Store.UpdateCDCStatus(t.ID, store.StatusRunning, t.ApprovalStatus)
		return nil
	}
	var sqls []string
	for _, item := range items {
		cols := selectedAlterColumns(item.Columns)
		existing, _ := ListSRColumns(ctx, db, targetDB, item.TargetTable)
		have := map[string]struct{}{}
		for _, name := range existing {
			have[strings.ToLower(name)] = struct{}{}
		}
		var missing []SchemaDiffColumn
		for _, c := range cols {
			if _, ok := have[strings.ToLower(c.Name)]; ok {
				continue
			}
			missing = append(missing, c)
		}
		if len(missing) == 0 {
			o.appendLog(t, "INFO", "starrocks", "列已存在，跳过 ALTER "+item.TargetTable)
		} else if stmt := BuildAlterAddColumnSQL(targetDB, item.TargetTable, missing); stmt != "" {
			sqls = append(sqls, stmt)
			if _, err := db.ExecContext(ctx, strings.TrimSuffix(stmt, ";")); err != nil && !srAlreadyExists(err) {
				return fail(sqls, fmt.Errorf("ALTER %s: %w", item.TargetTable, err))
			}
			o.appendLog(t, "INFO", "starrocks", stmt)
		}
		if err := wait(item.TargetTable); err != nil {
			return fail(sqls, err)
		}
	}
	o.appendLog(t, "INFO", "starrocks", "加列已完成，开始重建 Routine Load")
	sqls = append(sqls, o.rebuildAlterRoutineLoads(ctx, db, t, targetDB, parent, items, extra)...)
	extra["target_sql"] = strings.Join(sqls, "\n")
	delete(extra, "error_step")
	o.saveExtra(t, extra)
	_ = o.Store.UpdateCDCStatus(t.ID, store.StatusRunning, t.ApprovalStatus)
	return nil
}

type alterShardParent struct {
	ParentID string            `json:"parent_id"`
	SourceDB string            `json:"source_db"`
	Tables   []alterSchemaItem `json:"tables"`
}

// parseAlterShardParents 与主父任务共用目标表、合并进本任务的分库父任务。
func parseAlterShardParents(extra map[string]string) []alterShardParent {
	raw := strings.TrimSpace(extra["alter_schema_shard_parents"])
	if raw == "" {
		return nil
	}
	var out []alterShardParent
	if json.Unmarshal([]byte(raw), &out) != nil {
		return nil
	}
	return out
}

// alterRLInputFor 父任务的 Routine Load 链路参数。主父任务沿用子任务继承的链路参数；
// 合并进来的分库父任务只用它自己的链路参数。
func (o *Orchestrator) alterRLInputFor(parent *store.CDCTask, sourceDB string, sources []string, extra map[string]string, useChildPipeline bool) AlterRLInput {
	parentExtra := parseTaskExtra(parent.Description)
	childExtra := extra
	if !useChildPipeline {
		childExtra = map[string]string{}
	}
	brokers := o.resolveKafkaBrokers(parentExtra)
	if brokers == "" {
		brokers = o.resolveKafkaBrokers(extra)
	}
	_, _, _, prefix := childPipelineNames(childExtra, parentExtra)
	return AlterRLInput{
		ParentID:     parent.ID,
		SourceDB:     sourceDB,
		Env:          extra["env"],
		TopicPrefix:  prefix,
		Schema:       defaultStr(parentExtra["source_schema"], defaultStr(childExtra["source_schema"], "public")),
		Brokers:      brokers,
		Mode:         defaultStr(childExtra["debezium_mode"], defaultStr(parentExtra["debezium_mode"], extra["debezium_mode"])),
		SchemaMode:   defaultStr(childExtra["message_schema_mode"], defaultStr(parentExtra["message_schema_mode"], extra["message_schema_mode"])),
		Conc:         extraAtoi(parentExtra["routine_load_parallelism"], 3),
		SourceTables: sources,
	}
}

// rebuildAlterRoutineLoads 补字段后重建主父任务和合并进来的分库父任务的 Routine Load。
// 名字按目标端实际存在的解析，同名只处理一次（topic 取并集）。
func (o *Orchestrator) rebuildAlterRoutineLoads(ctx context.Context, db *sql.DB, t *store.CDCTask, targetDB string, parent *store.CDCTask, items []alterSchemaItem, extra map[string]string) []string {
	type member struct {
		task  *store.CDCTask
		items []alterSchemaItem
	}
	var members []member
	for _, sp := range parseAlterShardParents(extra) {
		m, merr := o.Store.GetCDC(sp.ParentID)
		if merr != nil || m == nil {
			o.appendLog(t, "WARN", "starrocks", "分库父任务 "+sp.ParentID+" 不存在，跳过其 Routine Load")
			continue
		}
		mi := items
		if len(sp.Tables) > 0 {
			mi = sp.Tables
		}
		members = append(members, member{task: m, items: mi})
	}
	offset := defaultStr(extra["kafka_default_offsets"], "OFFSET_BEGINNING")
	var sqls []string
	for _, item := range items {
		inputs := []AlterRLInput{o.alterRLInputFor(parent, t.SourceDB, item.SourceTables, extra, true)}
		for _, m := range members {
			for _, it := range m.items {
				if strings.EqualFold(it.TargetTable, item.TargetTable) {
					src := it.SourceTables
					if len(src) == 0 {
						src = item.SourceTables
					}
					inputs = append(inputs, o.alterRLInputFor(m.task, m.task.SourceDB, src, extra, false))
					break
				}
			}
		}
		srCols, _ := ListSRColumns(ctx, db, targetDB, item.TargetTable)
		plans, warns := PlanAlterRoutineLoads(ctx, db, targetDB, item.TargetTable, srCols, item.Columns, offset, inputs)
		for _, w := range warns {
			o.appendLog(t, "WARN", "starrocks", w)
		}
		for _, p := range plans {
			action, err := ensureRoutineLoad(ctx, db, targetDB, p.Name, p.CreateSQL, srCols)
			if err != nil {
				o.appendLog(t, "WARN", "starrocks", "Routine Load "+p.Name+"："+err.Error())
				continue
			}
			switch action {
			case "skip":
				o.appendLog(t, "INFO", "starrocks", "Routine Load "+p.Name+" 已覆盖最新列，跳过重建")
			case "resume":
				o.appendLog(t, "INFO", "starrocks", "Routine Load "+p.Name+" 已覆盖最新列，已 RESUME")
			default:
				o.appendLog(t, "INFO", "starrocks", "已重建 Routine Load "+p.Name)
				if p.CreateSQL != "" {
					sqls = append(sqls, p.CreateSQL)
				}
			}
		}
	}
	return sqls
}

func (o *Orchestrator) applyDeleteTask(ctx context.Context, t *store.CDCTask) error {
	target := t
	if strings.TrimSpace(t.ParentID) != "" {
		if parent, _ := o.Store.GetCDC(t.ParentID); parent != nil {
			target = parent
		}
	}
	if err := o.CleanupTaskResources(ctx, target); err != nil {
		o.appendLog(t, "WARN", "delete", err.Error())
	}
	extra := parseTaskExtra(target.Description)
	extra["pipeline_status"] = "deleted"
	extra["deleted"] = "true"
	o.saveExtra(target, extra)
	_ = o.Store.UpdateCDCStatus(target.ID, store.StatusDeleted, store.StatusApproved)
	_ = o.Store.UpdateCDCStatus(t.ID, store.StatusDeleted, store.StatusApproved)
	o.appendLog(t, "INFO", "delete", "已清理 Connector / Slot / Publication")
	return nil
}

func (o *Orchestrator) CleanupTaskResources(ctx context.Context, t *store.CDCTask) error {
	if t == nil {
		return fmt.Errorf("任务为空")
	}
	extra := parseTaskExtra(t.Description)
	pub := extra["publication_name"]
	slot := extra["slot_name"]
	connector := extra["connector_name"]
	bindings := ResolveOrBuildShardBindings(extra, t.SourceDB, pub, slot, connector)
	if len(bindings) == 0 {
		bindings = []ShardDbBinding{{DbName: t.SourceDB, PublicationName: pub, SlotName: slot, ConnectorName: connector}}
	}
	inst, _ := o.Store.GetInstance(t.SourceID)
	inst = TaskSourceInstance(inst, extra)
	var last error
	for _, b := range bindings {
		name := defaultStr(b.ConnectorName, connector)
		if name != "" && o.persistConnectBase(extra) != "" {
			if err := o.connectAction(ctx, extra, "DELETE", "/connectors/"+name, nil); err != nil {
				o.appendLog(t, "WARN", "debezium", "删除 connector "+name+" : "+err.Error())
				last = err
			}
		}
		if inst == nil {
			continue
		}
		db, err := dbmig.OpenInstance(ctx, inst, o.Secret, b.DbName)
		if err != nil {
			o.appendLog(t, "WARN", "pg", "连接 "+b.DbName+" : "+err.Error())
			last = err
			continue
		}
		if err := DropReplicationSlot(ctx, db, b.SlotName); err != nil {
			o.appendLog(t, "WARN", "pg", "drop slot "+b.SlotName+" : "+err.Error())
			last = err
		}
		if err := DropPublication(ctx, db, b.PublicationName); err != nil {
			o.appendLog(t, "WARN", "pg", "drop publication "+b.PublicationName+" : "+err.Error())
			last = err
		}
		db.Close()
	}
	return last
}

func (o *Orchestrator) applyRemoveTable(ctx context.Context, t *store.CDCTask) error {
	parent, err := o.parentTask(t)
	if err != nil {
		return err
	}
	extra := parseTaskExtra(t.Description)
	parentExtra := parseTaskExtra(parent.Description)
	inheritParentCDCNames(extra, parentExtra)
	tables := FilterProtectedPublicationTables(splitCSV(extra["tables"]))
	if len(tables) == 0 {
		return fmt.Errorf("未指定移除表")
	}
	inst, err := o.Store.GetInstance(parent.SourceID)
	if err != nil || inst == nil {
		return fmt.Errorf("源端实例不存在")
	}
	inst = TaskSourceInstance(inst, parentExtra)
	schema := defaultStr(parentExtra["source_schema"], defaultStr(extra["source_schema"], "public"))
	pub, slot, connector, _ := childPipelineNames(extra, parentExtra)
	bindings := ResolveOrBuildShardBindings(parentExtra, parent.SourceDB, pub, slot, connector)
	if len(bindings) == 0 {
		bindings = []ShardDbBinding{{DbName: parent.SourceDB, PublicationName: pub, SlotName: slot, ConnectorName: connector}}
	}
	_ = o.Store.UpdateCDCStatus(t.ID, store.StatusRunning, t.ApprovalStatus)
	for _, b := range bindings {
		if err := o.dropPublicationTables(ctx, inst, b.DbName, schema, b.PublicationName, tables); err != nil {
			extra["error_step"] = "pg"
			o.appendLog(t, "ERROR", "pg", err.Error())
			o.saveExtra(t, extra)
			_ = o.Store.UpdateCDCStatus(t.ID, store.StatusFailed, t.ApprovalStatus)
			return err
		}
		name := defaultStr(b.ConnectorName, connector)
		if name != "" && o.persistConnectBase(parentExtra) != "" {
			cfg, err := o.ConnectorConfig(ctx, parentExtra, name)
			if err != nil {
				extra["error_step"] = "debezium"
				o.appendLog(t, "ERROR", "debezium", err.Error())
				o.saveExtra(t, extra)
				_ = o.Store.UpdateCDCStatus(t.ID, store.StatusFailed, t.ApprovalStatus)
				return err
			}
			if cfg != nil {
				next := RemoveFromTableIncludeList(cfg["table.include.list"], schema, tables)
				if next != cfg["table.include.list"] {
					cfg["table.include.list"] = next
					if err := o.PutConnectorConfig(ctx, parentExtra, name, cfg); err != nil {
						extra["error_step"] = "debezium"
						o.appendLog(t, "ERROR", "debezium", err.Error())
						o.saveExtra(t, extra)
						_ = o.Store.UpdateCDCStatus(t.ID, store.StatusFailed, t.ApprovalStatus)
						return err
					}
					o.restartConnectorBestEffort(ctx, t, parentExtra, name)
				}
			}
		}
	}
	targets := targetTablesForRemoved(parentExtra, tables)
	o.routineLoadActionForTables(ctx, parent, parentExtra, "STOP", targets)
	removeTablesFromParent(parent, parentExtra, tables)
	o.saveExtra(parent, parentExtra)
	delete(extra, "error_step")
	extra["pipeline_status"] = "done"
	o.saveExtra(t, extra)
	_ = o.Store.UpdateCDCStatus(t.ID, store.StatusRunning, t.ApprovalStatus)
	o.appendLog(t, "INFO", "orchestrate", "remove_table 完成 "+strings.Join(tables, ","))
	return nil
}

func inheritParentCDCNames(extra, parentExtra map[string]string) {
	if extra == nil || parentExtra == nil {
		return
	}
	// 链路身份字段：父任务为准（覆盖子任务里可能串用的其它父任务名）。
	for _, k := range []string{"publication_name", "slot_name", "connector_name", "topic_prefix", "connector_id", "connect_base_url"} {
		if v := strings.TrimSpace(parentExtra[k]); v != "" {
			extra[k] = v
		}
	}
	// 其余字段：仅子任务为空时继承。
	for _, k := range []string{"source_schema", "debezium_mode", "message_schema_mode", "shard_db", "source_db_names", "source_db_prefix", "source_scope_mode", "shard_db_bindings", "auto_create_table", "env", "kafka_bootstrap_servers"} {
		if strings.TrimSpace(extra[k]) == "" && strings.TrimSpace(parentExtra[k]) != "" {
			extra[k] = parentExtra[k]
		}
	}
}

// childPipelineNames 子任务编排时链路身份以父任务为准，避免批量加表串用第一个父任务的 publication/slot/connector。
func childPipelineNames(extra, parentExtra map[string]string) (pub, slot, connector, topic string) {
	if parentExtra == nil {
		parentExtra = map[string]string{}
	}
	if extra == nil {
		extra = map[string]string{}
	}
	pub = defaultStr(parentExtra["publication_name"], extra["publication_name"])
	slot = defaultStr(parentExtra["slot_name"], extra["slot_name"])
	connector = defaultStr(parentExtra["connector_name"], extra["connector_name"])
	topic = defaultStr(parentExtra["topic_prefix"], extra["topic_prefix"])
	return
}

func mergeTablesIntoParent(parent *store.CDCTask, parentExtra map[string]string, tables []string, mappingsJSON string) {
	exist := map[string]struct{}{}
	cur := splitCSV(parentExtra["tables"])
	for _, t := range cur {
		exist[strings.ToLower(t)] = struct{}{}
	}
	for _, t := range tables {
		if _, ok := exist[strings.ToLower(t)]; ok {
			continue
		}
		cur = append(cur, t)
	}
	parentExtra["tables"] = strings.Join(cur, ",")
	if strings.TrimSpace(mappingsJSON) == "" {
		return
	}
	existMaps := ParseMappingsJSON(parentExtra["mappings"])
	addMaps := ParseMappingsJSON(mappingsJSON)
	for i := range addMaps {
		if strings.TrimSpace(addMaps[i].Source) == "" {
			addMaps[i].Source = "add_table"
		}
	}
	existMaps = append(existMaps, addMaps...)
	if b, err := json.Marshal(existMaps); err == nil {
		parentExtra["mappings"] = string(b)
	}
	_ = parent
}

func removeTablesFromParent(parent *store.CDCTask, parentExtra map[string]string, tables []string) {
	drop := map[string]struct{}{}
	for _, t := range tables {
		drop[strings.ToLower(strings.TrimSpace(t))] = struct{}{}
	}
	var kept []string
	for _, t := range splitCSV(parentExtra["tables"]) {
		if _, ok := drop[strings.ToLower(t)]; ok {
			continue
		}
		kept = append(kept, t)
	}
	parentExtra["tables"] = strings.Join(kept, ",")
	maps := ParseMappingsJSON(parentExtra["mappings"])
	var next []TableMapping
	for _, m := range maps {
		if strings.EqualFold(m.Status, "deleted") {
			next = append(next, m)
			continue
		}
		var src []string
		for _, s := range m.SourceTables {
			if _, ok := drop[strings.ToLower(s)]; ok {
				continue
			}
			src = append(src, s)
		}
		if len(src) == 0 {
			m.Status = "deleted"
			if strings.TrimSpace(m.Source) == "" || m.Source == "init" {
				m.Source = "remove_table"
			}
			next = append(next, m)
			continue
		}
		m.SourceTables = src
		next = append(next, m)
	}
	if b, err := json.Marshal(next); err == nil {
		parentExtra["mappings"] = string(b)
	}
	_ = parent
}

func targetTablesForRemoved(parentExtra map[string]string, tables []string) []string {
	drop := map[string]struct{}{}
	for _, t := range tables {
		drop[strings.ToLower(strings.TrimSpace(t))] = struct{}{}
	}
	seen := map[string]struct{}{}
	var out []string
	add := func(n string) {
		n = strings.TrimSpace(n)
		if n == "" {
			return
		}
		key := strings.ToLower(n)
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		out = append(out, n)
	}
	for _, m := range ParseMappingsJSON(parentExtra["mappings"]) {
		if strings.EqualFold(m.Status, "deleted") {
			continue
		}
		hit := false
		if _, ok := drop[strings.ToLower(m.TargetTable)]; ok {
			hit = true
		}
		for _, s := range m.SourceTables {
			if _, ok := drop[strings.ToLower(s)]; ok {
				hit = true
				break
			}
		}
		if hit {
			add(m.TargetTable)
		}
	}
	for _, t := range tables {
		add(t)
	}
	return out
}

func parseAlterSchemaItems(extra map[string]string) []alterSchemaItem {
	if extra == nil {
		return nil
	}
	raw := strings.TrimSpace(extra["alter_schema_tables"])
	if raw != "" {
		var items []alterSchemaItem
		if json.Unmarshal([]byte(raw), &items) == nil && len(items) > 0 {
			return items
		}
	}
	cols := splitCSV(extra["alter_columns"])
	var colItems []SchemaDiffColumn
	for _, n := range cols {
		colItems = append(colItems, SchemaDiffColumn{Name: n, SRType: "STRING", Selected: true})
	}
	var out []alterSchemaItem
	for _, tb := range splitCSV(extra["tables"]) {
		out = append(out, alterSchemaItem{TargetTable: tb, SourceTables: []string{tb}, Columns: colItems})
	}
	return out
}

func selectedAlterColumns(cols []SchemaDiffColumn) []SchemaDiffColumn {
	hasSelected := false
	for _, c := range cols {
		if c.Selected {
			hasSelected = true
			break
		}
	}
	var out []SchemaDiffColumn
	for _, c := range cols {
		if strings.TrimSpace(c.Name) == "" {
			continue
		}
		if hasSelected && !c.Selected {
			continue
		}
		c.Selected = true
		out = append(out, c)
	}
	return out
}

// mappingReusesParentTarget 分表扩展：目标表已在父 mappings 中则跳过 SR/RL 重建。
func mappingReusesParentTarget(m TableMapping, parentMaps []TableMapping) bool {
	tgt := strings.TrimSpace(m.TargetTable)
	if tgt == "" {
		return false
	}
	// 优先分表组；单表扩展到已有目标时同样复用
	for _, p := range parentMaps {
		if strings.EqualFold(strings.TrimSpace(p.Status), "deleted") {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(p.TargetTable), tgt) {
			return true
		}
	}
	return false
}

// splitAddTableMapsForProvision 拆出需完整建表的 mapping 与可复用目标表名。
func splitAddTableMapsForProvision(addMaps, parentMaps []TableMapping, tables []string) (need []TableMapping, reusedTargets []string) {
	if len(addMaps) == 0 {
		// 无 mappings 时按 tables 构造；若目标已在父中则记为 reused
		for _, t := range tables {
			t = strings.TrimSpace(t)
			if t == "" {
				continue
			}
			m := TableMapping{SourceTables: []string{t}, TargetTable: t}
			if mappingReusesParentTarget(m, parentMaps) {
				reusedTargets = append(reusedTargets, t)
				continue
			}
			need = append(need, m)
		}
		return need, uniqueFoldPreserve(reusedTargets)
	}
	for _, m := range addMaps {
		if strings.EqualFold(strings.TrimSpace(m.Status), "deleted") {
			continue
		}
		if mappingReusesParentTarget(m, parentMaps) {
			tgt := strings.TrimSpace(m.TargetTable)
			if tgt != "" {
				reusedTargets = append(reusedTargets, tgt)
			}
			continue
		}
		need = append(need, m)
	}
	return need, uniqueFoldPreserve(reusedTargets)
}

func uniqueFoldPreserve(in []string) []string {
	seen := map[string]struct{}{}
	var out []string
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		k := strings.ToLower(s)
		if _, ok := seen[k]; ok {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, s)
	}
	return out
}
