package handler

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"auto-dba/internal/cdc"
	"auto-dba/internal/middleware"
	"auto-dba/internal/store"
)

type batchConfigReq struct {
	TaskIDs    []string              `json:"task_ids"`
	Op         string                `json:"op"`
	Items      []cdc.BatchConfigItem `json:"items"`
	AssignedTo string                `json:"assigned_to"`
}

type batchConfigTaskView struct {
	ID      string           `json:"id"`
	Name    string           `json:"name"`
	Message string           `json:"message,omitempty"`
	Current []batchConfigCur `json:"current,omitempty"`
}

type batchConfigCur struct {
	Connector string `json:"connector"`
	Key       string `json:"key"`
	Value     string `json:"value"`
}

type batchConfigKeyTask struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Value string `json:"value"`
}

type batchConfigKeyView struct {
	Key   string               `json:"key"`
	Tasks []batchConfigKeyTask `json:"tasks"`
}

func (h *CDCHandler) BatchDebeziumConfigKeys(c *gin.Context) {
	var req struct {
		TaskIDs []string `json:"task_ids"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "参数错误"})
		return
	}
	ids := uniqueTrimmedIDs(req.TaskIDs)
	if len(ids) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"message": "请选择任务"})
		return
	}
	if len(ids) > cdcBatchAddTableMaxParents {
		c.JSON(http.StatusBadRequest, gin.H{"message": fmt.Sprintf("任务过多（最多 %d）", cdcBatchAddTableMaxParents)})
		return
	}
	parents, failed := h.batchConfigParents(c, ids)
	keys := batchConfigEditableKeys(parents)
	if failed == nil {
		failed = []batchConfigTaskView{}
	}
	c.JSON(http.StatusOK, gin.H{"data": gin.H{"keys": keys, "failed": failed}})
}

func batchConfigEditableKeys(parents []*store.CDCTask) []batchConfigKeyView {
	type taskCfg struct {
		id, name string
		cfg      map[string]string
	}
	rows := make([]taskCfg, 0, len(parents))
	keySet := map[string]struct{}{}
	for _, parent := range parents {
		if parent == nil {
			continue
		}
		cfg := cdc.CurrentConfigFromExtra(cdc.ParseTaskExtra(parent.Description))
		rows = append(rows, taskCfg{id: parent.ID, name: parent.Name, cfg: cfg})
		for key := range cfg {
			if cdc.IsBatchPrivateConfigKey(key) {
				continue
			}
			keySet[key] = struct{}{}
		}
	}
	names := make([]string, 0, len(keySet))
	for key := range keySet {
		names = append(names, key)
	}
	sort.Strings(names)
	out := make([]batchConfigKeyView, 0, len(names))
	for _, key := range names {
		tasks := make([]batchConfigKeyTask, 0, len(rows))
		for _, row := range rows {
			display := "（无此 key）"
			if val, ok := row.cfg[key]; ok {
				display = val
				if cdc.IsSensitiveConfigKey(key) {
					display = "********"
				}
			}
			tasks = append(tasks, batchConfigKeyTask{ID: row.id, Name: row.name, Value: display})
		}
		out = append(out, batchConfigKeyView{Key: key, Tasks: tasks})
	}
	return out
}

func (h *CDCHandler) BatchDebeziumConfigPreview(c *gin.Context) {
	req, items, ok := bindBatchConfigReq(c)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 90*time.Second)
	defer cancel()
	parents, failed := h.batchConfigParents(c, req.TaskIDs)
	submit, skipped, moreFailed := h.classifyBatchConfig(ctx, parents, req.Op, items)
	failed = append(failed, moreFailed...)
	c.JSON(http.StatusOK, gin.H{"data": gin.H{
		"op":                req.Op,
		"approval_required": h.cdcApprovalRequired("config_patch"),
		"submit":            batchConfigSubmitViews(submit),
		"skipped":           skipped,
		"failed":            failed,
	}})
}

func (h *CDCHandler) BatchDebeziumConfigSubmit(c *gin.Context) {
	req, items, ok := bindBatchConfigReq(c)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 90*time.Second)
	defer cancel()
	parents, failed := h.batchConfigParents(c, req.TaskIDs)
	submit, skipped, moreFailed := h.classifyBatchConfig(ctx, parents, req.Op, items)
	failed = append(failed, moreFailed...)
	if len(submit) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{
			"message": "没有需要提交的任务",
			"data":    gin.H{"skipped": skipped, "failed": failed},
		})
		return
	}
	needApproval := h.cdcApprovalRequired("config_patch")
	reviewer := strings.TrimSpace(req.AssignedTo)
	if needApproval && reviewer == "" {
		c.JSON(http.StatusBadRequest, gin.H{"message": "请选择审核人"})
		return
	}
	c.Set(ctxCDCDeferApply, true)
	var shared *store.Issue
	var createdIDs []string
	var created []batchConfigTaskView
	user := middleware.Username(c)
	for _, row := range submit {
		parent := row.parent
		child := store.CDCTask{
			ID:       uuid.NewString(),
			Name:     batchConfigChildName(parent.Name, req.Op),
			TaskType: "config_patch",
			SourceID: parent.SourceID,
			TargetID: parent.TargetID,
			SourceDB: parent.SourceDB,
			TargetDB: parent.TargetDB,
			ParentID: parent.ID,
			TenantID: parent.TenantID,
		}
		child.Description = encodeCDCExtraJSON("", map[string]any{
			"config_patch_op":    req.Op,
			"config_patch_items": items,
			"parent_name":        parent.Name,
			"created_by":         user,
			"assigned_to":        reviewer,
		})
		if needApproval && shared == nil {
			issue, ierr := h.createSharedCDCIssue(c, &child, reviewer)
			if ierr != nil {
				c.JSON(http.StatusBadRequest, gin.H{"message": ierr.Error()})
				return
			}
			shared = issue
		}
		saved, err := h.persistCDCTaskShared(c, &child, shared, reviewer)
		if err != nil {
			failed = append(failed, batchConfigTaskView{ID: parent.ID, Name: parent.Name, Message: err.Error()})
			continue
		}
		createdIDs = append(createdIDs, saved.ID)
		created = append(created, batchConfigTaskView{ID: parent.ID, Name: parent.Name, Current: row.view.Current})
	}
	if len(createdIDs) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"message": "没有任务提交成功", "data": gin.H{"skipped": skipped, "failed": failed}})
		return
	}
	issueID := ""
	if shared != nil {
		issueID = shared.ID
		summary := batchConfigIssueSummary(req.Op, items, created)
		_ = h.Store.UpdateIssueSQL(shared.ID, summary)
	}
	if !needApproval {
		h.applyConfigPatchesInBackground(issueID, createdIDs)
	}
	msg := "已提交审核，通过后按单个任务执行"
	if !needApproval {
		msg = "审批已关闭，开始按单个任务执行"
	}
	c.JSON(http.StatusOK, gin.H{"message": msg, "data": gin.H{
		"issue_id": issueID,
		"created":  len(createdIDs),
		"submit":   created,
		"skipped":  skipped,
		"failed":   failed,
	}})
}

type classifiedParent struct {
	parent *store.CDCTask
	view   batchConfigTaskView
}

func batchConfigSubmitViews(rows []classifiedParent) []batchConfigTaskView {
	out := make([]batchConfigTaskView, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.view)
	}
	return out
}

func bindBatchConfigReq(c *gin.Context) (batchConfigReq, []cdc.BatchConfigItem, bool) {
	var req batchConfigReq
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "参数错误"})
		return req, nil, false
	}
	req.Op = strings.ToLower(strings.TrimSpace(req.Op))
	items := make([]cdc.BatchConfigItem, 0, len(req.Items))
	for _, it := range req.Items {
		items = append(items, cdc.BatchConfigItem{Key: strings.TrimSpace(it.Key), Value: it.Value})
	}
	if err := cdc.ValidateBatchConfigItems(req.Op, items); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return req, nil, false
	}
	if len(uniqueTrimmedIDs(req.TaskIDs)) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"message": "请选择任务"})
		return req, nil, false
	}
	if len(uniqueTrimmedIDs(req.TaskIDs)) > cdcBatchAddTableMaxParents {
		c.JSON(http.StatusBadRequest, gin.H{"message": fmt.Sprintf("任务过多（最多 %d）", cdcBatchAddTableMaxParents)})
		return req, nil, false
	}
	req.Items = items
	return req, items, true
}

func (h *CDCHandler) batchConfigParents(c *gin.Context, ids []string) ([]*store.CDCTask, []batchConfigTaskView) {
	var parents []*store.CDCTask
	var failed []batchConfigTaskView
	seen := map[string]struct{}{}
	for _, id := range uniqueTrimmedIDs(ids) {
		got := h.loadVisibleCDCInit(c, id)
		if got == nil {
			failed = append(failed, batchConfigTaskView{ID: id, Message: "任务不存在"})
			continue
		}
		root := h.cdcRootTask(got)
		if root == nil || root.TaskType != "init" {
			failed = append(failed, batchConfigTaskView{ID: id, Name: got.Name, Message: "只能选择初始化任务"})
			continue
		}
		if _, ok := seen[root.ID]; ok {
			continue
		}
		seen[root.ID] = struct{}{}
		if root.Status == store.StatusPending || root.ApprovalStatus == store.StatusPending {
			failed = append(failed, batchConfigTaskView{ID: root.ID, Name: root.Name, Message: "待审批任务不能修改配置"})
			continue
		}
		parents = append(parents, root)
	}
	return parents, failed
}

func (h *CDCHandler) classifyBatchConfig(ctx context.Context, parents []*store.CDCTask, op string, items []cdc.BatchConfigItem) ([]classifiedParent, []batchConfigTaskView, []batchConfigTaskView) {
	var submit []classifiedParent
	var skipped, failed []batchConfigTaskView
	for _, parent := range parents {
		cfgs, current, err := h.loadParentConnectorConfigs(ctx, parent, items)
		view := batchConfigTaskView{ID: parent.ID, Name: parent.Name, Current: current}
		if err != nil {
			view.Message = err.Error()
			failed = append(failed, view)
			continue
		}
		if cdc.BatchConfigAlreadyDone(cfgs, op, items) {
			if op == "delete" {
				view.Message = "该任务没有这个 key，已跳过"
			} else {
				view.Message = "已经有相同配置，已跳过"
			}
			skipped = append(skipped, view)
			continue
		}
		submit = append(submit, classifiedParent{parent: parent, view: view})
	}
	return submit, skipped, failed
}

func (h *CDCHandler) loadParentConnectorConfigs(ctx context.Context, parent *store.CDCTask, items []cdc.BatchConfigItem) ([]map[string]string, []batchConfigCur, error) {
	if p := h.orch().TaskConnectorPresence(ctx, parent); p.State == cdc.PresenceNotFound || p.State == cdc.PresenceUnreachable {
		msg := "Connector 在 Connect 上不存在"
		if p.State == cdc.PresenceUnreachable {
			msg = "Debezium Connect 不可达"
		}
		if p.Message != "" && p.State == cdc.PresenceUnreachable {
			msg = p.Message
		}
		return nil, nil, fmt.Errorf("%s", msg)
	}
	extra := cdc.ParseTaskExtra(parent.Description)
	names := h.orch().TaskConnectorNames(parent)
	if len(names) == 0 {
		return nil, nil, fmt.Errorf("没有 Connector")
	}
	cfgs := make([]map[string]string, 0, len(names))
	var current []batchConfigCur
	for _, name := range names {
		cfg, err := h.orch().ConnectorConfig(ctx, extra, name)
		if err != nil {
			return nil, nil, fmt.Errorf("读取 %s 配置失败: %w", name, err)
		}
		if len(cfg) == 0 {
			return nil, nil, fmt.Errorf("Connector %s 在 Connect 上不存在", name)
		}
		cfgs = append(cfgs, cfg)
		for _, it := range items {
			val, ok := cfg[it.Key]
			if !ok {
				val = ""
			}
			if cdc.IsSensitiveConfigKey(it.Key) && ok {
				val = "********"
			}
			if !ok {
				current = append(current, batchConfigCur{Connector: name, Key: it.Key, Value: "（无此 key）"})
				continue
			}
			current = append(current, batchConfigCur{Connector: name, Key: it.Key, Value: val})
		}
	}
	return cfgs, current, nil
}

func batchConfigChildName(parentName, op string) string {
	action := "修改配置"
	if op == "delete" {
		action = "删除配置"
	}
	name := strings.TrimSpace(parentName)
	if name == "" {
		name = "cdc"
	}
	return name + "_" + action
}

func batchConfigIssueSummary(op string, items []cdc.BatchConfigItem, tasks []batchConfigTaskView) string {
	action := "新增或修改"
	if op == "delete" {
		action = "删除"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "批量修改 Debezium 配置（%s）\n", action)
	for _, it := range items {
		if op == "delete" {
			fmt.Fprintf(&b, "删除 key：%s\n", it.Key)
			continue
		}
		val := it.Value
		if cdc.IsSensitiveConfigKey(it.Key) {
			val = "********"
		}
		fmt.Fprintf(&b, "%s = %s\n", it.Key, val)
	}
	b.WriteString("任务：\n")
	for _, t := range tasks {
		fmt.Fprintf(&b, "- %s\n", t.Name)
	}
	b.WriteString("审核通过后按单个任务执行。")
	return b.String()
}

func (h *CDCHandler) applyConfigPatchesInBackground(issueID string, taskIDs []string) {
	go func() {
		failed := false
		for _, id := range taskIDs {
			errCh := make(chan error, 1)
			if !h.orch().ApplyInBackground(id, cdc.ChildApplyTimeout, func(err error) { errCh <- err }) {
				failed = true
				continue
			}
			if err := <-errCh; err != nil {
				failed = true
			}
		}
		if failed || strings.TrimSpace(issueID) == "" || h.Store == nil {
			return
		}
		cur, err := h.Store.GetIssue(issueID)
		if err != nil || cur == nil || cur.Status != store.StatusApproved {
			return
		}
		_ = h.Store.UpdateIssueStatus(issueID, store.StatusExecuted, "")
	}()
}
