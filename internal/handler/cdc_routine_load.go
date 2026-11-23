package handler

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"auto-dba/internal/cdc"
	"auto-dba/internal/dbmig"
	"auto-dba/internal/store"
)

// rlTaskCtx Routine Load 修改接口共用的上下文：绑定写在根任务上，名字按当前任务解析。
type rlTaskCtx struct {
	task     *store.CDCTask
	root     *store.CDCTask
	targetDB string
	db       *sql.DB
	spec     cdc.RoutineLoadSpec
}

func (h *CDCHandler) openRoutineLoadCtx(c *gin.Context, ctx context.Context) (*rlTaskCtx, int, string) {
	t, err := h.Store.GetCDCInTenant(c.Param("id"), effectiveListTenantID(h.Store, c))
	if err != nil || t == nil {
		return nil, http.StatusNotFound, "任务不存在"
	}
	root := h.cdcRootTask(t)
	extra := cdc.ParseTaskExtra(t.Description)
	rootExtra := cdc.ParseTaskExtra(root.Description)
	if extra["auto_create_table"] == "false" {
		return nil, http.StatusBadRequest, "手动建表模式的任务不由平台管理 Routine Load"
	}
	targetID := firstNonEmpty(t.TargetID, root.TargetID)
	targetDB := firstNonEmpty(t.TargetDB, root.TargetDB)
	if targetID == "" || targetDB == "" {
		return nil, http.StatusBadRequest, "目标端未配置"
	}
	inst, err := resolveTaskInstance(h.Store, c, t, targetID)
	if err != nil || inst == nil {
		return nil, http.StatusBadRequest, "目标实例不存在"
	}
	db, err := dbmig.OpenInstance(ctx, cdc.TaskTargetInstance(inst, cdc.TaskTargetExtra(h.Store, t, extra)), h.Secret, targetDB)
	if err != nil {
		return nil, http.StatusBadRequest, "连接目标端失败: " + err.Error()
	}
	return &rlTaskCtx{task: t, root: root, targetDB: targetDB, db: db, spec: cdc.NewRoutineLoadSpec(t, extra, rootExtra)}, 0, ""
}

func (x *rlTaskCtx) resolve(jobs []cdc.TargetRoutineLoad, table string) cdc.PipelineRoutineLoad {
	return cdc.ResolveRoutineLoadFromJobs(jobs, x.spec, table)
}

// RoutineLoadCandidates 目标库里的作业，同表、未停止的排在前面。
func (h *CDCHandler) RoutineLoadCandidates(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 20*time.Second)
	defer cancel()
	x, code, msg := h.openRoutineLoadCtx(c, ctx)
	if x == nil {
		c.JSON(code, gin.H{"message": msg})
		return
	}
	defer x.db.Close()
	table := strings.TrimSpace(c.Query("table"))
	jobs, err := cdc.ListTargetRoutineLoads(ctx, x.db, x.targetDB)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "SHOW ALL ROUTINE LOAD 失败: " + err.Error()})
		return
	}
	rank := func(j cdc.TargetRoutineLoad) int {
		r := 0
		if table != "" && !strings.EqualFold(j.Table, table) {
			r += 2
		}
		if !cdc.RoutineLoadActive(j.State) {
			r++
		}
		return r
	}
	sort.SliceStable(jobs, func(i, k int) bool {
		if ri, rk := rank(jobs[i]), rank(jobs[k]); ri != rk {
			return ri < rk
		}
		return jobs[i].Name < jobs[k].Name
	})
	out := gin.H{"items": nonNilRLJobs(jobs), "target_db": x.targetDB}
	if table != "" {
		cur := x.resolve(jobs, table)
		out["current"] = cur
		out["derived_name"] = x.spec.DerivedName(table)
	}
	c.JSON(http.StatusOK, gin.H{"data": out})
}

func nonNilRLJobs(in []cdc.TargetRoutineLoad) []cdc.TargetRoutineLoad {
	if in == nil {
		return []cdc.TargetRoutineLoad{}
	}
	return in
}

// RoutineLoadBind 只改平台绑定的作业名；name 为空表示解除绑定。
func (h *CDCHandler) RoutineLoadBind(c *gin.Context) {
	var req struct {
		TargetTable string `json:"target_table"`
		Name        string `json:"name"`
		Confirm     bool   `json:"confirm"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "参数错误"})
		return
	}
	table, name := strings.TrimSpace(req.TargetTable), strings.TrimSpace(req.Name)
	if table == "" {
		c.JSON(http.StatusBadRequest, gin.H{"message": "目标表不能为空"})
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 20*time.Second)
	defer cancel()
	x, code, msg := h.openRoutineLoadCtx(c, ctx)
	if x == nil {
		c.JSON(code, gin.H{"message": msg})
		return
	}
	defer x.db.Close()
	if name != "" {
		jobs, err := cdc.ListTargetRoutineLoads(ctx, x.db, x.targetDB)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"message": "SHOW ALL ROUTINE LOAD 失败: " + err.Error()})
			return
		}
		job, ok := cdc.FindRoutineLoad(jobs, name)
		if !ok {
			c.JSON(http.StatusBadRequest, gin.H{"message": fmt.Sprintf("目标库 %s 里没有作业 %s", x.targetDB, name)})
			return
		}
		name = job.Name
		var warns []string
		if !strings.EqualFold(job.Table, table) {
			warns = append(warns, fmt.Sprintf("作业 %s 写入的是表 %s，不是 %s", job.Name, job.Table, table))
		}
		if !cdc.RoutineLoadActive(job.State) {
			warns = append(warns, fmt.Sprintf("作业 %s 当前状态 %s", job.Name, job.State))
		}
		if len(warns) > 0 && !req.Confirm {
			c.JSON(http.StatusOK, gin.H{"need_confirm": true, "warning": strings.Join(warns, "；")})
			return
		}
	}
	before := x.spec.Bindings[strings.ToLower(table)]
	if err := h.writeRoutineLoadBinding(x.root, table, name); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	op, _ := cdcRequestActor(c)
	logMsg := fmt.Sprintf("用户 %s 将表 %s 的 Routine Load 绑定为 %s", op, table, name)
	if name == "" {
		logMsg = fmt.Sprintf("用户 %s 解除表 %s 的 Routine Load 绑定（原 %s），恢复自动解析", op, table, defaultStrH(before, "无"))
	} else if before != "" {
		logMsg += "（原 " + before + "）"
	}
	h.logRoutineLoad(x.root, op, "INFO", logMsg)
	if x.task.ID != x.root.ID {
		h.logRoutineLoad(x.task, op, "INFO", logMsg)
	}
	c.JSON(http.StatusOK, gin.H{"message": "已保存", "name": name})
}

func defaultStrH(s, d string) string {
	if strings.TrimSpace(s) == "" {
		return d
	}
	return s
}

func (h *CDCHandler) writeRoutineLoadBinding(root *store.CDCTask, table, name string) error {
	fresh, err := h.Store.GetCDC(root.ID)
	if err != nil || fresh == nil {
		return fmt.Errorf("读取根任务失败")
	}
	fields, err := cdc.SetRoutineLoadBinding(cdc.ParseTaskExtra(fresh.Description), table, name)
	if err != nil {
		return err
	}
	if len(fields) == 0 {
		return nil
	}
	if err := cdc.WriteTaskExtraFields(h.Store, fresh, fields); err != nil {
		return fmt.Errorf("写回任务失败: %w", err)
	}
	root.Description = fresh.Description
	return nil
}

func (h *CDCHandler) logRoutineLoad(t *store.CDCTask, op, level, msg string) {
	if t == nil {
		return
	}
	_ = h.Store.InsertCDCLog(&store.CDCSyncLog{TaskID: t.ID, Level: level, Step: "starrocks", Operator: op, Message: msg})
}

type rlRenamePlan struct {
	OldName    string   `json:"old_name"`
	NewName    string   `json:"new_name"`
	Table      string   `json:"table"`
	State      string   `json:"state"`
	ShowCreate string   `json:"show_create"`
	CreateSQL  string   `json:"create_sql"`
	Partitions []string `json:"partitions"`
	Offsets    []string `json:"offsets"`
	Steps      []string `json:"steps"`
}

func (h *CDCHandler) planRoutineLoadRename(ctx context.Context, x *rlTaskCtx, table, newName string) (*rlRenamePlan, string) {
	if !cdc.ValidRoutineLoadName(newName) {
		return nil, "新名字只能包含字母、数字、下划线，且不能以数字开头"
	}
	jobs, err := cdc.ListTargetRoutineLoads(ctx, x.db, x.targetDB)
	if err != nil {
		return nil, "SHOW ALL ROUTINE LOAD 失败: " + err.Error()
	}
	cur := x.resolve(jobs, table)
	if !cdc.RoutineLoadActive(cur.State) {
		reason := cur.Reason
		if reason == "" {
			reason = "状态 " + cur.State
		}
		return nil, fmt.Sprintf("表 %s 没有可重建的作业：%s。请先绑定已有作业", table, reason)
	}
	if strings.EqualFold(cur.Name, newName) {
		return nil, "新名字和当前名字相同"
	}
	if j, ok := cdc.FindRoutineLoad(jobs, newName); ok && cdc.RoutineLoadActive(j.State) {
		return nil, fmt.Sprintf("目标库已有作业 %s（%s）", j.Name, j.State)
	}
	job, _ := cdc.FindRoutineLoad(jobs, cur.Name)
	show, err := cdc.ShowCreateRoutineLoad(ctx, x.db, x.targetDB, cur.Name)
	if err != nil {
		return nil, "读取建作业语句失败: " + err.Error()
	}
	parts, offs, err := cdc.ParseRLProgress(job.Progress)
	if err != nil {
		return nil, err.Error()
	}
	createSQL, err := cdc.BuildRenamedRoutineLoadSQL(show, x.targetDB, newName, parts, offs)
	if err != nil {
		return nil, "生成新建作业语句失败: " + err.Error()
	}
	q := func(n string) string { return fmt.Sprintf("`%s`.`%s`", x.targetDB, n) }
	steps := []string{}
	if !strings.EqualFold(cur.State, "PAUSED") {
		steps = append(steps, "PAUSE ROUTINE LOAD FOR "+q(cur.Name)+";")
	}
	steps = append(steps, "-- 暂停后重新读取 Progress，按各分区已消费位点 + 1 创建新作业", createSQL)
	if strings.EqualFold(cur.State, "PAUSED") {
		steps = append(steps, "PAUSE ROUTINE LOAD FOR "+q(newName)+";  -- 原作业是暂停状态，新作业保持暂停")
	}
	steps = append(steps, "STOP ROUTINE LOAD FOR "+q(cur.Name)+";")
	return &rlRenamePlan{
		OldName: cur.Name, NewName: newName, Table: table, State: cur.State,
		ShowCreate: show, CreateSQL: createSQL, Partitions: parts, Offsets: offs, Steps: steps,
	}, ""
}

type rlRenameReq struct {
	TargetTable string `json:"target_table"`
	NewName     string `json:"new_name"`
}

func bindRLRenameReq(c *gin.Context) (string, string, bool) {
	var req rlRenameReq
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "参数错误"})
		return "", "", false
	}
	table, name := strings.TrimSpace(req.TargetTable), strings.TrimSpace(req.NewName)
	if table == "" || name == "" {
		c.JSON(http.StatusBadRequest, gin.H{"message": "目标表和新名字不能为空"})
		return "", "", false
	}
	return table, name, true
}

// RoutineLoadRenamePreview 预览按新名字重建作业的 SQL 和起始位点。
func (h *CDCHandler) RoutineLoadRenamePreview(c *gin.Context) {
	table, newName, ok := bindRLRenameReq(c)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 20*time.Second)
	defer cancel()
	x, code, msg := h.openRoutineLoadCtx(c, ctx)
	if x == nil {
		c.JSON(code, gin.H{"message": msg})
		return
	}
	defer x.db.Close()
	plan, perr := h.planRoutineLoadRename(ctx, x, table, newName)
	if plan == nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": perr})
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": plan})
}

// RoutineLoadRename 暂停旧作业，按位点用新名字创建，成功后停止旧作业并绑定新名字；创建失败时恢复旧作业。
func (h *CDCHandler) RoutineLoadRename(c *gin.Context) {
	table, newName, ok := bindRLRenameReq(c)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 90*time.Second)
	defer cancel()
	x, code, msg := h.openRoutineLoadCtx(c, ctx)
	if x == nil {
		c.JSON(code, gin.H{"message": msg})
		return
	}
	defer x.db.Close()
	plan, perr := h.planRoutineLoadRename(ctx, x, table, newName)
	if plan == nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": perr})
		return
	}
	op, _ := cdcRequestActor(c)
	logT := x.root
	h.logRoutineLoad(logT, op, "INFO", fmt.Sprintf("用户 %s 开始将表 %s 的 Routine Load %s 重建为 %s", op, table, plan.OldName, newName))
	res, err := cdc.RecreateRoutineLoad(ctx, x.db, x.targetDB, plan.OldName, plan.State, plan.ShowCreate, newName, func(level, msg string) {
		h.logRoutineLoad(logT, op, level, msg)
	})
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	warns := res.Warnings
	parts, offs, createSQL := res.Partitions, res.Offsets, res.CreateSQL
	if err := h.writeRoutineLoadBinding(x.root, table, newName); err != nil {
		warns = append(warns, "绑定新名字失败: "+err.Error())
	}
	h.logRoutineLoad(logT, op, "INFO", fmt.Sprintf("表 %s 的 Routine Load 已从 %s 重建为 %s", table, plan.OldName, newName))
	if x.task.ID != x.root.ID {
		h.logRoutineLoad(x.task, op, "INFO", fmt.Sprintf("表 %s 的 Routine Load 已从 %s 重建为 %s", table, plan.OldName, newName))
	}
	c.JSON(http.StatusOK, gin.H{
		"message": "已重建为 " + newName, "warning": strings.Join(warns, "；"),
		"create_sql": createSQL, "partitions": parts, "offsets": offs,
	})
}
