package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"auto-dba/internal/cdc"
	"auto-dba/internal/dbmig"
	"auto-dba/internal/middleware"
	"auto-dba/internal/store"
)

const cdcBatchAddTableMaxParents = 128

func (h *CDCHandler) resolveInitTask(id, tenantID string) (*store.CDCTask, error) {
	t, err := h.Store.GetCDCInTenant(id, tenantID)
	if err != nil || t == nil {
		return nil, fmt.Errorf("任务不存在")
	}
	if t.TaskType == "init" || strings.TrimSpace(t.ParentID) == "" {
		return t, nil
	}
	parent, err := h.Store.GetCDCInTenant(t.ParentID, tenantID)
	if err != nil || parent == nil {
		return nil, fmt.Errorf("父任务不存在")
	}
	return parent, nil
}

func (h *CDCHandler) SchemaDiff(c *gin.Context) {
	init, err := h.resolveInitTask(c.Param("id"), middleware.TenantID(c))
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"message": err.Error()})
		return
	}
	var req struct {
		TargetTable  string              `json:"target_table"`
		SourceTables []string            `json:"source_tables"`
		ColumnNames  []string            `json:"column_names"`
		Items        []schemaDiffReqItem `json:"items"`
	}
	_ = c.ShouldBindJSON(&req)
	extra := cdc.ParseTaskExtra(init.Description)
	schema := extra["source_schema"]
	if schema == "" {
		schema = "public"
	}
	maps := cdc.ParseMappingsJSON(extra["mappings"])
	items := schemaDiffTargets(req.TargetTable, req.SourceTables, req.Items, maps, extra["tables"])
	if len(items) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"message": "请指定 target_table 或父任务映射"})
		return
	}
	wantCols := map[string]struct{}{}
	for _, n := range req.ColumnNames {
		if s := strings.TrimSpace(n); s != "" {
			wantCols[strings.ToLower(s)] = struct{}{}
		}
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 30*time.Second)
	defer cancel()
	srcInst, _ := resolveTaskInstance(h.Store, c, init, init.SourceID)
	if srcInst == nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "源端实例不存在"})
		return
	}
	pgDB, err := dbmig.OpenInstance(ctx, cdc.TaskSourceInstance(srcInst, extra), h.Secret, init.SourceDB)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "连接源端失败: " + err.Error()})
		return
	}
	defer pgDB.Close()

	var srDB interface{ Close() error }
	var srWarn string
	var srQuery = func(target string) ([]string, error) {
		return nil, fmt.Errorf("目标端未连接")
	}
	if init.TargetID != "" && init.TargetDB != "" {
		if tgt, _ := resolveTaskInstance(h.Store, c, init, init.TargetID); tgt != nil {
			if db, oerr := dbmig.OpenInstance(ctx, tgt, h.Secret, init.TargetDB); oerr == nil {
				srDB = db
				srQuery = func(target string) ([]string, error) {
					return cdc.ListSRColumns(ctx, db, init.TargetDB, target)
				}
			} else {
				srWarn = "目标端 StarRocks 暂不可用，仅返回 PG 候选列：" + oerr.Error()
			}
		}
	} else {
		srWarn = "未配置目标端，仅返回 PG 候选列"
	}
	if srDB != nil {
		defer srDB.Close()
	}

	out := make([]cdc.SchemaDiffItem, 0, len(items))
	for _, it := range items {
		item := cdc.SchemaDiffItem{TargetTable: it.target, SourceTables: it.sources}
		if srWarn != "" {
			item.Warnings = append(item.Warnings, srWarn)
		}
		var groups [][]cdc.ColumnInfo
		for _, src := range it.sources {
			cols, cerr := cdc.ListPGColumns(ctx, pgDB, schema, src)
			if cerr != nil {
				item.Error = cerr.Error()
				break
			}
			groups = append(groups, cols)
		}
		if item.Error != "" {
			out = append(out, item)
			continue
		}
		if len(wantCols) > 0 {
			for gi, g := range groups {
				var filtered []cdc.ColumnInfo
				for _, col := range g {
					if _, ok := wantCols[strings.ToLower(col.Name)]; ok {
						filtered = append(filtered, col)
					}
				}
				groups[gi] = filtered
			}
		}
		srNames, serr := srQuery(it.target)
		if serr != nil {
			item.Warnings = append(item.Warnings, serr.Error())
			srNames = nil
		}
		item.ColumnsToAdd = cdc.DiffShardColumns(it.sources, groups, srNames)
		out = append(out, item)
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "data": gin.H{"init_task_id": init.ID, "items": out}})
}

func (h *CDCHandler) SchemaMigrateSQL(c *gin.Context) {
	init, err := h.resolveInitTask(c.Param("id"), middleware.TenantID(c))
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"message": err.Error()})
		return
	}
	var req struct {
		TargetTable         string `json:"target_table"`
		KafkaDefaultOffsets string `json:"kafka_default_offsets"`
		Items               []struct {
			TargetTable  string                 `json:"target_table"`
			SourceTables []string               `json:"source_tables"`
			Columns      []cdc.SchemaDiffColumn `json:"columns"`
		} `json:"items"`
		Columns        []cdc.SchemaDiffColumn `json:"columns"`
		ShardParentIDs []string               `json:"shard_parent_ids"`
	}
	if err := c.ShouldBindJSON(&req); err != nil && c.Request.ContentLength > 0 {
		c.JSON(http.StatusBadRequest, gin.H{"message": "请求体无效"})
		return
	}
	targetDB := init.TargetDB
	primary := newMigrateRLSource(init)
	extra := primary.extra
	members := make([]migrateRLSource, 0, len(req.ShardParentIDs))
	for _, id := range uniqueNonEmpty(req.ShardParentIDs) {
		if id == init.ID {
			continue
		}
		m, merr := h.resolveInitTask(id, middleware.TenantID(c))
		if merr != nil {
			c.JSON(http.StatusBadRequest, gin.H{"message": "分库父任务 " + id + "：" + merr.Error()})
			return
		}
		members = append(members, newMigrateRLSource(m))
	}

	// 重建 Routine Load 的列清单要包含目标表已有列，连不上目标端时只能按新增列生成并提示。
	ctx, cancel := context.WithTimeout(c.Request.Context(), 20*time.Second)
	defer cancel()
	var srCols func(target string) ([]string, error)
	srWarn := ""
	if init.TargetID != "" && targetDB != "" {
		if tgt, _ := resolveTaskInstance(h.Store, c, init, init.TargetID); tgt != nil {
			if db, oerr := dbmig.OpenInstance(ctx, tgt, h.Secret, targetDB); oerr == nil {
				defer db.Close()
				srCols = func(target string) ([]string, error) { return cdc.ListSRColumns(ctx, db, targetDB, target) }
			} else {
				srWarn = "目标端 StarRocks 暂不可用，Routine Load 列清单只含新增列，执行前请核对：" + oerr.Error()
			}
		}
	} else {
		srWarn = "未配置目标端，Routine Load 列清单只含新增列，执行前请核对"
	}

	type migrateRL struct {
		ParentID  string `json:"parent_id"`
		SourceDB  string `json:"source_db"`
		Name      string `json:"name"`
		PauseSQL  string `json:"pause_sql"`
		StopSQL   string `json:"stop_sql"`
		CreateSQL string `json:"create_sql"`
	}
	type migrateItem struct {
		TargetTable     string            `json:"target_table"`
		RoutineLoadName string            `json:"routine_load_name,omitempty"`
		ExecutionOrder  []string          `json:"execution_order"`
		SQLs            map[string]string `json:"sqls"`
		RoutineLoads    []migrateRL       `json:"routine_loads,omitempty"`
		Warnings        []string          `json:"warnings,omitempty"`
	}
	var items []migrateItem
	var sqls []string
	offset := firstNonEmpty(req.KafkaDefaultOffsets, extra["kafka_default_offsets"], "OFFSET_BEGINNING")
	buildOne := func(target string, sources []string, cols []cdc.SchemaDiffColumn) {
		if strings.TrimSpace(target) == "" {
			return
		}
		var warns []string
		if srWarn != "" {
			warns = append(warns, srWarn)
		}
		var existing []string
		if srCols != nil {
			got, serr := srCols(target)
			if serr != nil {
				warns = append(warns, "读取目标表列失败："+serr.Error())
			} else {
				existing = got
			}
		}
		plan := primary.plan(targetDB, target, sources, existing, cols, offset)
		item := migrateItem{
			TargetTable:     target,
			RoutineLoadName: primary.rlName(target),
			ExecutionOrder:  []string{"pause", "stop", "alter", "create"},
			SQLs:            plan,
			Warnings:        warns,
		}
		if len(members) == 0 {
			items = append(items, item)
			for _, k := range []string{"pause_sql", "stop_sql", "alter_sql", "create_sql"} {
				if plan[k] != "" {
					sqls = append(sqls, plan[k])
				}
			}
			return
		}
		// 分库共用目标表：ALTER 只出现一次，各分库的 Routine Load 各自暂停、停止、重建。
		seen := map[string]struct{}{}
		addRL := func(s migrateRLSource, p map[string]string) {
			name := s.rlName(target)
			if _, dup := seen[strings.ToLower(name)]; dup {
				return
			}
			seen[strings.ToLower(name)] = struct{}{}
			item.RoutineLoads = append(item.RoutineLoads, migrateRL{
				ParentID: s.task.ID, SourceDB: s.task.SourceDB, Name: name,
				PauseSQL: p["pause_sql"], StopSQL: p["stop_sql"], CreateSQL: p["create_sql"],
			})
		}
		addRL(primary, plan)
		for _, m := range members {
			addRL(m, m.plan(targetDB, target, sources, existing, cols, offset))
		}
		items = append(items, item)
		for _, rl := range item.RoutineLoads {
			if rl.PauseSQL != "" {
				sqls = append(sqls, rl.PauseSQL)
			}
		}
		for _, rl := range item.RoutineLoads {
			if rl.StopSQL != "" {
				sqls = append(sqls, rl.StopSQL)
			}
		}
		if plan["alter_sql"] != "" {
			sqls = append(sqls, plan["alter_sql"])
		}
		for _, rl := range item.RoutineLoads {
			if rl.CreateSQL != "" {
				sqls = append(sqls, rl.CreateSQL)
			}
		}
	}
	if len(req.Items) > 0 {
		for _, it := range req.Items {
			buildOne(it.TargetTable, it.SourceTables, it.Columns)
		}
	} else if req.TargetTable != "" {
		buildOne(req.TargetTable, nil, req.Columns)
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "data": gin.H{"init_task_id": init.ID, "sql": strings.Join(sqls, "\n"), "items": items}})
}

// migrateRLSource 一个父任务生成 Routine Load 迁移语句所需的链路参数。
type migrateRLSource struct {
	task    *store.CDCTask
	extra   map[string]string
	maps    []cdc.TableMapping
	mode    string
	brokers string
	prefix  string
	schema  string
	conc    int
}

func newMigrateRLSource(t *store.CDCTask) migrateRLSource {
	extra := cdc.ParseTaskExtra(t.Description)
	s := migrateRLSource{
		task:    t,
		extra:   extra,
		maps:    cdc.ParseMappingsJSON(extra["mappings"]),
		mode:    extra["debezium_mode"],
		brokers: extra["kafka_bootstrap_servers"],
		prefix:  extra["topic_prefix"],
		schema:  extra["source_schema"],
		conc:    3,
	}
	if s.schema == "" {
		s.schema = "public"
	}
	if n, err := strconv.Atoi(strings.TrimSpace(extra["routine_load_parallelism"])); err == nil && n > 0 {
		s.conc = n
	}
	return s
}

func (s migrateRLSource) rlName(target string) string {
	return cdc.RoutineLoadNameFor(s.extra["env"], s.task.SourceDB, s.prefix, target)
}

func (s migrateRLSource) plan(targetDB, target string, sources, existing []string, cols []cdc.SchemaDiffColumn, offset string) map[string]string {
	src := uniqueNonEmpty(sources)
	if len(src) == 0 {
		for _, m := range s.maps {
			if strings.EqualFold(m.TargetTable, target) {
				src = uniqueNonEmpty(m.SourceTables)
				break
			}
		}
	}
	topicTable := target
	if len(src) > 0 {
		topicTable = src[0]
	}
	topic := s.prefix
	if topic != "" {
		topic = s.prefix + "." + s.schema + "." + topicTable
	}
	return cdc.BuildAlterMigratePlanOpts(targetDB, target, s.brokers, topic, s.mode, existing, cols, s.conc, offset, s.extra["message_schema_mode"], s.extra["env"], s.task.SourceDB, s.prefix)
}

func (h *CDCHandler) BatchAddTablePrecheck(c *gin.Context) {
	var raw map[string]any
	if err := c.ShouldBindJSON(&raw); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	ids := cdcParentIDsFromMap(raw)
	if len(ids) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"message": "请至少选择一个 parent_id"})
		return
	}
	if len(ids) > cdcBatchAddTableMaxParents {
		c.JSON(http.StatusBadRequest, gin.H{"message": fmt.Sprintf("父任务过多（最多 %d）", cdcBatchAddTableMaxParents)})
		return
	}
	newTables := jsonAnyStringSlice(raw["tables"])
	if len(newTables) == 0 {
		t := hydrateCDCFromMap(raw)
		newTables = extraCSVTables(t.Description)
	}
	items := make([]gin.H, 0, len(ids))
	okN, skipN, failN := 0, 0, 0
	resolved := make([]*store.CDCTask, len(ids))
	for i, id := range ids {
		if p := h.loadVisibleCDCInit(c, id); p != nil && p.TaskType == "init" && p.Status == store.StatusRunning {
			resolved[i] = p
		}
	}
	states := h.parentTableStates(c.Request.Context(), resolved)
	for idx, id := range ids {
		item := gin.H{"parent_id": id}
		checks := make([]gin.H, 0, 4)
		addCheck := func(code, name, level, status, msg string) {
			checks = append(checks, gin.H{"code": code, "name": name, "level": level, "status": status, "message": msg})
		}
		p := h.loadVisibleCDCInit(c, id)
		if p == nil || p.TaskType != "init" {
			addCheck("parent_task", "父任务", "required", "failed", "不是初始化任务")
			item["ok"] = false
			item["ready"] = false
			item["message"] = "不是初始化任务"
			item["checks"] = checks
			failN++
			items = append(items, item)
			continue
		}
		item["parent_name"] = p.Name
		item["source_db"] = p.SourceDB
		item["source_instance_id"] = p.SourceID
		if p.Status != store.StatusRunning {
			addCheck("parent_status", "父任务状态", "required", "failed", "仅 running 的初始化任务可加表，当前: "+string(p.Status))
			item["ok"] = false
			item["ready"] = false
			item["message"] = "父任务状态须为 running"
			item["checks"] = checks
			failN++
			items = append(items, item)
			continue
		}
		addCheck("parent_status", "父任务状态", "required", "passed", string(p.Status))
		pe := cdc.ParseTaskExtra(p.Description)
		if pe["publication_name"] == "" || pe["connector_name"] == "" {
			addCheck("parent_pipeline", "父任务链路", "required", "failed", "父任务尚未具备 Publication / Connector")
			item["ok"] = false
			item["ready"] = false
			item["message"] = "父任务尚未具备 Publication / Connector"
			item["checks"] = checks
			failN++
			items = append(items, item)
			continue
		}
		addCheck("parent_pipeline", "父任务链路", "required", "passed", pe["publication_name"]+" / "+pe["connector_name"])
		if inst, _ := h.Store.GetInstance(p.SourceID); inst == nil {
			addCheck("source_instance", "源端实例", "required", "failed", "源端实例不存在")
			item["ok"] = false
			item["ready"] = false
			item["message"] = "源端实例不存在"
			item["checks"] = checks
			failN++
			items = append(items, item)
			continue
		}
		addCheck("source_instance", "源端实例", "required", "passed", p.SourceID)
		kept, already, missing := states[idx].splitAddTables(newTables)
		skipped := append(append([]string{}, already...), missing...)
		if len(already) > 0 {
			addCheck("already_synced", "已同步表", "warning", "warning", "将跳过: "+cdc.JoinSample(already, 20))
		}
		if len(missing) > 0 {
			addCheck("missing_tables", "该库不存在", "warning", "warning", "将跳过: "+cdc.JoinSample(missing, 20))
		}
		item["missing_tables"] = missing
		if len(kept) == 0 {
			msg := "所选表均已在该任务同步"
			if len(missing) > 0 {
				msg = "所选表均已同步或该库不存在"
			}
			addCheck("tables_to_add", "待加表", "required", "passed", msg)
			item["ok"] = true
			item["ready"] = true
			item["skipped"] = true
			item["message"] = msg
			item["skipped_tables"] = skipped
			item["checks"] = checks
			skipN++
			items = append(items, item)
			continue
		}
		addCheck("tables_to_add", "待加表", "required", "passed", fmt.Sprintf("%d 张", len(kept)))
		item["ok"] = true
		item["ready"] = true
		item["tables"] = kept
		item["skipped_tables"] = skipped
		item["checks"] = checks
		okN++
		items = append(items, item)
	}
	c.JSON(http.StatusOK, gin.H{
		"ok": failN == 0, "ready": failN == 0,
		"data": gin.H{"ready_count": okN, "skipped": skipN, "failed": failN, "items": items},
	})
}

// resolveBatchWantTables 与预检一致：优先请求体 tables，再回落 Description。
func resolveBatchWantTables(raw map[string]any, desc string) []string {
	want := jsonAnyStringSlice(raw["tables"])
	if len(want) == 0 {
		want = extraCSVTables(desc)
	}
	return want
}

func batchAddSkipMessage(missing []string) string {
	if len(missing) > 0 {
		return "所选表均已同步或该库不存在"
	}
	return "所选表均已在该任务同步"
}

func (h *CDCHandler) BatchAddTable(c *gin.Context) {
	var raw map[string]any
	if err := c.ShouldBindJSON(&raw); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	ids := cdcParentIDsFromMap(raw)
	if len(ids) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"message": "请至少选择一个 parent_id"})
		return
	}
	if len(ids) > cdcBatchAddTableMaxParents {
		c.JSON(http.StatusBadRequest, gin.H{"message": fmt.Sprintf("父任务过多（最多 %d）", cdcBatchAddTableMaxParents)})
		return
	}
	parents := make([]*store.CDCTask, 0, len(ids))
	for _, id := range ids {
		p := h.loadVisibleCDCInit(c, id)
		if p == nil || p.TaskType != "init" {
			c.JSON(http.StatusBadRequest, gin.H{"message": "parent " + id + " 不是初始化任务"})
			return
		}
		parents = append(parents, p)
	}
	base := hydrateCDCFromMap(raw)
	base.TaskType = "add_table"
	if base.SourceID == "" {
		base.SourceID = parents[0].SourceID
		base.SourceDB = parents[0].SourceDB
	}
	if base.Name == "" {
		base.Name = parents[0].Name + "_加表"
	}
	newTables := resolveBatchWantTables(raw, base.Description)
	if len(newTables) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"message": "未选择待加表"})
		return
	}
	items := make([]gin.H, 0, len(parents))
	okN, skipN, failN := 0, 0, 0
	var shared *store.Issue
	needApproval := h.cdcApprovalRequired("add_table")
	states := h.parentTableStates(c.Request.Context(), parents)
	c.Set(ctxCDCAddTablesPrefiltered, true)
	for idx, p := range parents {
		kept, _, missing := states[idx].splitAddTables(newTables)
		item := gin.H{"parent_id": p.ID, "parent_name": p.Name}
		if len(missing) > 0 {
			item["missing_tables"] = missing
		}
		if len(kept) == 0 {
			item["skipped"] = true
			item["message"] = batchAddSkipMessage(missing)
			skipN++
			items = append(items, item)
			continue
		}
		child := base
		child.ID = ""
		child.IssueID = ""
		child.ParentID = p.ID
		child.SourceID = p.SourceID
		child.TargetID = p.TargetID
		child.SourceDB = p.SourceDB
		child.TargetDB = p.TargetDB
		child.Description = rewriteCDCTaskTables(base.Description, kept)
		if child.Name == "" || len(parents) > 1 {
			child.Name = strings.TrimSpace(base.Name)
			if child.Name == "" {
				child.Name = p.Name + "_加表"
			} else if len(parents) > 1 {
				child.Name = child.Name + "_" + p.Name
			}
		}
		if err := h.prepareCDCCreate(c, &child); err != nil {
			item["ok"] = false
			item["message"] = err.Error()
			failN++
			items = append(items, item)
			continue
		}
		if needApproval && shared == nil {
			issue, ierr := h.createSharedCDCIssue(c, &child, cdcReviewersFromMap(raw)...)
			if ierr != nil {
				item["ok"] = false
				item["message"] = ierr.Error()
				failN++
				items = append(items, item)
				continue
			}
			shared = issue
		}
		created, err := h.persistCDCTaskShared(c, &child, shared, cdcReviewersFromMap(raw)...)
		if err != nil {
			item["ok"] = false
			item["message"] = err.Error()
			failN++
			items = append(items, item)
			continue
		}
		item["ok"] = true
		item["task"] = created
		okN++
		items = append(items, item)
	}
	issueID := ""
	if shared != nil {
		issueID = shared.ID
	}
	c.JSON(http.StatusOK, gin.H{"ok": failN == 0, "data": gin.H{"created": okN, "skipped": skipN, "failed": failN, "items": items, "issue_id": issueID}})
}

func (h *CDCHandler) BatchAlterSchemaPrecheck(c *gin.Context) {
	var raw map[string]any
	if err := c.ShouldBindJSON(&raw); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	ids := cdcParentIDsFromMap(raw)
	if len(ids) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"message": "请至少选择一个 parent_id"})
		return
	}
	if len(ids) > cdcBatchAddTableMaxParents {
		c.JSON(http.StatusBadRequest, gin.H{"message": fmt.Sprintf("父任务过多（最多 %d）", cdcBatchAddTableMaxParents)})
		return
	}
	base := hydrateCDCFromMap(raw)
	wanted := extraCSVTables(base.Description)
	alterItems := parseAlterSchemaTargets(base.Description)
	if len(wanted) == 0 {
		for _, it := range alterItems {
			wanted = append(wanted, it)
		}
	}
	if len(wanted) == 0 {
		wanted = jsonAnyStringSlice(raw["tables"])
	}
	items := make([]gin.H, 0, len(ids))
	okN, skipN, failN := 0, 0, 0
	for _, id := range ids {
		item := gin.H{"parent_id": id}
		checks := make([]gin.H, 0, 3)
		addCheck := func(code, name, level, status, msg string) {
			checks = append(checks, gin.H{"code": code, "name": name, "level": level, "status": status, "message": msg})
		}
		p := h.loadVisibleCDCInit(c, id)
		if p == nil || p.TaskType != "init" {
			addCheck("parent_task", "父任务", "required", "failed", "不是初始化任务")
			item["ok"] = false
			item["ready"] = false
			item["message"] = "不是初始化任务"
			item["checks"] = checks
			failN++
			items = append(items, item)
			continue
		}
		item["parent_name"] = p.Name
		item["source_db"] = p.SourceDB
		synced := extraCSVTables(p.Description)
		kept := intersectFold(wanted, synced)
		if len(kept) == 0 {
			addCheck("target_tables", "目标表", "required", "passed", "该任务没有匹配的目标表")
			item["ok"] = true
			item["ready"] = true
			item["skipped"] = true
			item["message"] = "该任务没有匹配的目标表"
			item["checks"] = checks
			skipN++
			items = append(items, item)
			continue
		}
		addCheck("target_tables", "目标表", "required", "passed", fmt.Sprintf("%d 张", len(kept)))
		item["ok"] = true
		item["ready"] = true
		item["tables"] = kept
		item["checks"] = checks
		okN++
		items = append(items, item)
	}
	c.JSON(http.StatusOK, gin.H{
		"ok": failN == 0, "ready": failN == 0,
		"data": gin.H{"ready_count": okN, "skipped": skipN, "failed": failN, "items": items},
	})
}

func (h *CDCHandler) BatchAlterSchema(c *gin.Context) {
	var raw map[string]any
	if err := c.ShouldBindJSON(&raw); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	ids := cdcParentIDsFromMap(raw)
	if len(ids) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"message": "请至少选择一个 parent_id"})
		return
	}
	if len(ids) > cdcBatchAddTableMaxParents {
		c.JSON(http.StatusBadRequest, gin.H{"message": fmt.Sprintf("父任务过多（最多 %d）", cdcBatchAddTableMaxParents)})
		return
	}
	parents := make([]*store.CDCTask, 0, len(ids))
	for _, id := range ids {
		p := h.loadVisibleCDCInit(c, id)
		if p == nil || p.TaskType != "init" {
			c.JSON(http.StatusBadRequest, gin.H{"message": "parent " + id + " 不是初始化任务"})
			return
		}
		parents = append(parents, p)
	}
	reviewers := cdcReviewersFromMap(raw)
	base := hydrateCDCFromMap(raw)
	base.TaskType = "alter_schema"
	if base.SourceID == "" {
		base.SourceID = parents[0].SourceID
		base.SourceDB = parents[0].SourceDB
	}
	if base.Name == "" {
		base.Name = parents[0].Name + "_加列"
	}
	wanted := resolveBatchWantTables(raw, base.Description)
	alterItems := parseAlterSchemaTargets(base.Description)
	if len(wanted) == 0 {
		for _, it := range alterItems {
			wanted = append(wanted, it)
		}
	}
	if len(wanted) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"message": "未选择待加列目标表"})
		return
	}
	items := make([]gin.H, 0, len(parents))
	okN, skipN, failN := 0, 0, 0
	var shared *store.Issue
	needApproval := h.cdcApprovalRequired("alter_schema")
	eligible := make([]*store.CDCTask, 0, len(parents))
	for _, p := range parents {
		synced := h.listOccupiedSourceTables(p)
		kept := intersectFold(wanted, synced)
		item := gin.H{"parent_id": p.ID, "parent_name": p.Name}
		if len(kept) == 0 {
			item["skipped"] = true
			item["message"] = "该任务没有匹配的目标表"
			skipN++
			items = append(items, item)
			continue
		}
		if !alterSchemaParentHasColumns(raw, p.ID) {
			item["skipped"] = true
			item["message"] = "目标 StarRocks 表已包含所选字段"
			skipN++
			items = append(items, item)
			continue
		}
		eligible = append(eligible, p)
	}
	groups := groupAlterParentsByTarget(eligible, func(p *store.CDCTask) []string {
		return alterParentTargetTables(raw, p.ID, alterItems)
	})
	for _, g := range groups {
		p := g.Primary
		item := gin.H{"parent_id": p.ID, "parent_name": p.Name}
		memberItems := func(ok bool, msg string) {
			for _, m := range g.Members {
				mi := gin.H{"parent_id": m.ID, "parent_name": m.Name, "merged_into": p.ID}
				if ok {
					mi["skipped"] = true
					mi["message"] = "与 " + p.Name + " 共用目标表，已合并到同一任务"
					skipN++
				} else {
					mi["ok"] = false
					mi["message"] = msg
					failN++
				}
				items = append(items, mi)
			}
		}
		if len(g.Members) > 0 {
			ids := []string{p.ID}
			for _, m := range g.Members {
				ids = append(ids, m.ID)
			}
			item["shard_parent_ids"] = ids
		}
		child := base
		child.ID = ""
		child.IssueID = ""
		child.ParentID = p.ID
		child.SourceID = p.SourceID
		child.TargetID = p.TargetID
		child.SourceDB = p.SourceDB
		child.TargetDB = p.TargetDB
		child.Description = mergeAlterShardDesc(base.Description, p.ID, g.Members)
		if child.Name == "" || len(parents) > 1 {
			child.Name = strings.TrimSpace(base.Name)
			if child.Name == "" {
				child.Name = p.Name + "_加列"
			} else if len(parents) > 1 {
				child.Name = child.Name + "_" + p.Name
			}
		}
		if err := h.prepareCDCCreate(c, &child); err != nil {
			item["ok"] = false
			item["message"] = err.Error()
			failN++
			items = append(items, item)
			memberItems(false, err.Error())
			continue
		}
		if needApproval && shared == nil {
			issue, ierr := h.createSharedCDCIssue(c, &child, reviewers...)
			if ierr != nil {
				item["ok"] = false
				item["message"] = ierr.Error()
				failN++
				items = append(items, item)
				memberItems(false, ierr.Error())
				continue
			}
			shared = issue
		}
		created, err := h.persistCDCTaskShared(c, &child, shared, reviewers...)
		if err != nil {
			item["ok"] = false
			item["message"] = err.Error()
			failN++
			items = append(items, item)
			memberItems(false, err.Error())
			continue
		}
		item["ok"] = true
		item["task"] = created
		okN++
		items = append(items, item)
		memberItems(true, "")
	}
	issueID := ""
	if shared != nil {
		issueID = shared.ID
	}
	c.JSON(http.StatusOK, gin.H{"ok": failN == 0, "data": gin.H{"created": okN, "skipped": skipN, "failed": failN, "items": items, "issue_id": issueID}})
}

func parseAlterSchemaTargets(desc string) []string {
	extra := cdc.ParseTaskExtra(desc)
	raw := strings.TrimSpace(extra["alter_schema_tables"])
	if raw == "" {
		return nil
	}
	var items []struct {
		TargetTable string `json:"target_table"`
	}
	if json.Unmarshal([]byte(raw), &items) != nil {
		return nil
	}
	var out []string
	for _, it := range items {
		if s := strings.TrimSpace(it.TargetTable); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func intersectFold(a, b []string) []string {
	m := map[string]struct{}{}
	for _, x := range b {
		m[strings.ToLower(x)] = struct{}{}
	}
	var out []string
	for _, x := range a {
		if _, ok := m[strings.ToLower(x)]; ok {
			out = append(out, x)
		}
	}
	return out
}

type schemaDiffTarget struct {
	target  string
	sources []string
}

type schemaDiffReqItem struct {
	TargetTable  string   `json:"target_table"`
	SourceTables []string `json:"source_tables"`
}

func schemaDiffTargets(target string, sources []string, items []schemaDiffReqItem, maps []cdc.TableMapping, tablesCSV string) []schemaDiffTarget {
	if len(items) == 0 {
		return buildSchemaDiffTargets(target, sources, maps, tablesCSV)
	}
	out := make([]schemaDiffTarget, 0, len(items))
	for _, it := range items {
		name := strings.TrimSpace(it.TargetTable)
		if name == "" {
			continue
		}
		src := uniqueNonEmpty(it.SourceTables)
		if len(src) == 0 {
			for _, m := range maps {
				if strings.EqualFold(m.TargetTable, name) {
					src = uniqueNonEmpty(m.SourceTables)
					break
				}
			}
		}
		if len(src) == 0 {
			src = []string{name}
		}
		out = append(out, schemaDiffTarget{target: name, sources: src})
	}
	return out
}

func buildSchemaDiffTargets(target string, sources []string, maps []cdc.TableMapping, tablesCSV string) []schemaDiffTarget {
	target = strings.TrimSpace(target)
	if target != "" {
		src := sources
		if len(src) == 0 {
			for _, m := range maps {
				if strings.EqualFold(m.TargetTable, target) {
					src = m.SourceTables
					break
				}
			}
		}
		if len(src) == 0 {
			src = []string{target}
		}
		return []schemaDiffTarget{{target: target, sources: src}}
	}
	var out []schemaDiffTarget
	for _, m := range maps {
		if strings.TrimSpace(m.TargetTable) == "" {
			continue
		}
		src := m.SourceTables
		if len(src) == 0 {
			src = []string{m.TargetTable}
		}
		out = append(out, schemaDiffTarget{target: m.TargetTable, sources: src})
	}
	if len(out) > 0 {
		return out
	}
	for _, t := range strings.Split(tablesCSV, ",") {
		t = strings.TrimSpace(t)
		if t != "" {
			out = append(out, schemaDiffTarget{target: t, sources: []string{t}})
		}
	}
	return out
}

func extraCSVTables(desc string) []string {
	extra := cdc.ParseTaskExtra(desc)
	var out []string
	for _, p := range strings.FieldsFunc(extra["tables"], func(r rune) bool { return r == ',' || r == '，' }) {
		if s := strings.TrimSpace(p); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func subtractFold(all, drop []string) []string {
	m := map[string]struct{}{}
	for _, d := range drop {
		m[strings.ToLower(d)] = struct{}{}
	}
	var out []string
	for _, a := range all {
		if _, ok := m[strings.ToLower(a)]; ok {
			continue
		}
		out = append(out, a)
	}
	return out
}

func uniqueNonEmpty(in []string) []string {
	seen := map[string]struct{}{}
	var out []string
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}
