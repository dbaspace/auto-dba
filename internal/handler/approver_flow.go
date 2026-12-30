package handler

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"auto-dba/internal/middleware"
	"auto-dba/internal/store"
	"github.com/gin-gonic/gin"
)

type approverTarget struct {
	InstanceID string
	DBName     string
}

type approverPreview struct {
	TemplateID    string
	TemplateScope string
	TemplateName  string
	ResourceTid   string
	Stages        []store.ApproverStage
	Message       string
}

func (h *TicketHandler) writeCloudApplyApprovers(c *gin.Context) {
	tpl, err := h.Store.TenantCloudApplyTemplate(middleware.TenantID(c))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	if tpl == nil {
		c.JSON(http.StatusOK, gin.H{"data": []any{}, "stages": []store.ApproverStage{}})
		return
	}
	active, err := h.previewStageUsers(tpl.Stages)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	stages := make([]store.ApproverStage, 0, len(tpl.Stages))
	msg := ""
	for _, st := range tpl.Stages {
		names := active[st.Title]
		stages = append(stages, store.ApproverStage{Title: st.Title, Approvers: names})
		if len(names) == 0 && msg == "" {
			msg = "级别「" + st.Title + "」没有可用审核人"
		}
	}
	if len(stages) == 0 && msg == "" {
		msg = "云资产申请模版没有可用级别"
	}
	c.JSON(http.StatusOK, gin.H{
		"data":          []any{},
		"template_id":   tpl.ID,
		"template_name": tpl.Name,
		"stages":        stages,
		"message":       msg,
	})
}

// previewApproverFlow 单个目标的模版预览。没绑模版时 TemplateID 为空，调用方走原来的平铺名单。
func (h *TicketHandler) previewApproverFlow(instanceID, dbName, issueType string) (*approverPreview, error) {
	if h == nil || h.Store == nil {
		return &approverPreview{}, nil
	}
	lookup := strings.TrimSpace(dbName)
	if instanceID != "" && lookup != "" {
		row, err := h.Store.FindDatabase(instanceID, lookup)
		if err != nil {
			return nil, err
		}
		if row == nil {
			records, err := h.Store.ListDatabases(instanceID, "")
			if err != nil {
				return nil, err
			}
			resolved := resolveDbNameForApprover(instanceID, dbName, records, false, "")
			if resolved == "" {
				lookup = ""
			} else {
				lookup = resolved
			}
		}
	}
	tpl, level1, tid, err := h.templateForTarget(instanceID, lookup, issueType)
	if err != nil || tpl == nil {
		return &approverPreview{ResourceTid: tid}, err
	}
	stages := []store.ApproverStage{{Title: "库审批", Approvers: level1}}
	msg := ""
	if len(level1) == 0 {
		msg = "请先在已登记库配置库审核人"
	}
	active, ferr := h.previewStageUsers(tpl.Stages)
	if ferr != nil {
		return nil, ferr
	}
	for _, st := range tpl.Stages {
		names := active[st.Title]
		stages = append(stages, store.ApproverStage{Title: st.Title, Approvers: names})
		if len(names) == 0 && msg == "" {
			msg = "级别「" + st.Title + "」没有可用审核人"
		}
	}
	return &approverPreview{
		TemplateID: tpl.ID, TemplateScope: tpl.Scope, TemplateName: tpl.Name, ResourceTid: tid, Stages: stages, Message: msg,
	}, nil
}

func (h *TicketHandler) previewStageUsers(stages []store.ApproverStage) (map[string][]string, error) {
	all := []string{}
	for _, st := range stages {
		all = append(all, st.Approvers...)
	}
	active, err := h.Store.PreviewActiveUsernames(all)
	if err != nil {
		return nil, err
	}
	canon := map[string]string{}
	for _, name := range active {
		canon[strings.ToLower(name)] = name
	}
	out := map[string][]string{}
	for _, st := range stages {
		names := make([]string, 0, len(st.Approvers))
		seen := map[string]struct{}{}
		for _, name := range st.Approvers {
			got, ok := canon[strings.ToLower(strings.TrimSpace(name))]
			if !ok {
				continue
			}
			if _, dup := seen[strings.ToLower(got)]; dup {
				continue
			}
			seen[strings.ToLower(got)] = struct{}{}
			names = append(names, got)
		}
		out[st.Title] = names
	}
	return out, nil
}

func (h *TicketHandler) templateForTarget(instanceID, dbName, issueType string) (*store.ApproverTemplate, []string, string, error) {
	tpl, db, tid, err := h.Store.ResolveApproverTemplate(instanceID, dbName, issueType)
	if err != nil || tpl == nil {
		return nil, nil, tid, err
	}
	level1, err := h.level1Approvers(db, tid)
	if err != nil {
		return nil, nil, tid, err
	}
	return tpl, level1, tid, nil
}

func (h *TicketHandler) level1Approvers(db *store.Database, resourceTid string) ([]string, error) {
	if db == nil {
		return nil, nil
	}
	names, err := h.Store.ActiveMemberUsernames(resourceTid, store.ExpandApproverNames(db.Approvers))
	return names, err
}

func (h *TicketHandler) databaseHasApproverTemplate(instanceID, dbName, issueType string) bool {
	tpl, _, _, err := h.templateForTarget(instanceID, dbName, issueType)
	return err == nil && tpl != nil
}

// dqlStageExtra 查询工单在模版之外要补的合规条件。两项都不成立时不补级。
type dqlStageExtra struct {
	Over  bool
	Plain bool
}

func globalApproverTargetsMatch(tenantIDs []string) bool {
	if len(tenantIDs) < 2 {
		return true
	}
	first := strings.TrimSpace(tenantIDs[0])
	for _, id := range tenantIDs[1:] {
		if first == "" || first != strings.TrimSpace(id) {
			return false
		}
	}
	return true
}

// buildSubmitApprovalFlow 多个目标必须落到同一份模版。都没绑时返回 nil，调用方保持单级审批。
func (h *TicketHandler) buildSubmitApprovalFlow(issueType string, targets []approverTarget, picks []string, extra *dqlStageExtra) (*store.ApprovalFlow, string) {
	if h == nil || h.Store == nil || len(targets) == 0 {
		return nil, ""
	}
	type resolved struct {
		tpl    *store.ApproverTemplate
		level1 []string
		dbName string
	}
	rows := make([]resolved, 0, len(targets))
	tenantIDs := make([]string, 0, len(targets))
	for _, t := range targets {
		tpl, level1, tid, err := h.templateForTarget(t.InstanceID, t.DBName, issueType)
		if err != nil {
			return nil, err.Error()
		}
		rows = append(rows, resolved{tpl: tpl, level1: level1, dbName: t.DBName})
		tenantIDs = append(tenantIDs, tid)
	}
	var tpl *store.ApproverTemplate
	bound := 0
	for _, row := range rows {
		if row.tpl == nil {
			continue
		}
		bound++
		if tpl == nil {
			tpl = row.tpl
			continue
		}
		if tpl.ID != row.tpl.ID {
			return nil, "所选目标的审核人模版不一致，请分开提交"
		}
	}
	if bound == 0 {
		return nil, ""
	}
	if bound != len(rows) {
		return nil, "所选目标的审核人模版不一致，请分开提交"
	}
	if tpl.IsGlobal() && !globalApproverTargetsMatch(tenantIDs) {
		return nil, "共用全局模版的目标必须属于同一租户，请按租户分开提交"
	}
	union := []string{}
	seen := map[string]struct{}{}
	for _, row := range rows {
		if len(row.level1) == 0 {
			name := strings.TrimSpace(row.dbName)
			if name == "" {
				return nil, "请先在已登记库配置库审核人"
			}
			return nil, "请先在已登记库配置库审核人（" + name + "）"
		}
		for _, n := range row.level1 {
			key := strings.ToLower(n)
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			union = append(union, n)
		}
	}
	custom := make([]store.ApproverStage, 0, len(tpl.Stages))
	for _, st := range tpl.Stages {
		names, err := h.Store.ActiveUsernames(st.Approvers)
		if err != nil {
			return nil, err.Error()
		}
		if len(names) == 0 {
			return nil, "级别「" + st.Title + "」没有可用审核人"
		}
		custom = append(custom, store.ApproverStage{Title: st.Title, Approvers: names})
	}
	appended, msg := h.dqlComplianceStages(custom, extra)
	if msg != "" {
		return nil, msg
	}
	stages, msg := assembleFlowStages(union, custom, appended, picks)
	if msg != "" {
		return nil, msg
	}
	return &store.ApprovalFlow{
		TemplateID: tpl.ID, TemplateName: tpl.Name, Current: 0, Stages: stages,
	}, ""
}

// assembleFlowStages 库审批之后先放缺的 DBA、安全关，再放模版里原有的自定义级别。
func assembleFlowStages(union []string, custom, appended []store.ApproverStage, picks []string) ([]store.ApprovalFlowStage, string) {
	cleanPicks := make([]string, 0, len(picks))
	for _, p := range picks {
		if s := strings.TrimSpace(p); s != "" {
			cleanPicks = append(cleanPicks, s)
		}
	}
	need := 1 + len(appended) + len(custom)
	if len(cleanPicks) != need {
		return nil, "请为每一级选择审核人"
	}
	if !usernameInList(cleanPicks[0], union) {
		return nil, "库审批的审核人不在库审核人名单中"
	}
	stages := []store.ApprovalFlowStage{{
		Title: "库审批", Approvers: union, Assignee: canonicalName(cleanPicks[0], union),
	}}
	for i, st := range appended {
		pick := cleanPicks[1+i]
		if err := dqlNamedApproverError(st.Title, st.Approvers, pick); err != nil {
			return nil, err.Error()
		}
		stages = append(stages, store.ApprovalFlowStage{
			Title: st.Title, Approvers: st.Approvers, Assignee: canonicalName(pick, st.Approvers),
		})
	}
	base := 1 + len(appended)
	for i, st := range custom {
		if !usernameInList(cleanPicks[base+i], st.Approvers) {
			return nil, "「" + st.Title + "」的审核人不在该级名单中"
		}
		stages = append(stages, store.ApprovalFlowStage{
			Title: st.Title, Approvers: st.Approvers, Assignee: canonicalName(cleanPicks[base+i], st.Approvers),
		})
	}
	return stages, ""
}

func (h *TicketHandler) dqlComplianceStages(custom []store.ApproverStage, extra *dqlStageExtra) ([]store.ApproverStage, string) {
	if h == nil || h.Store == nil || extra == nil || (!extra.Over && !extra.Plain) {
		return nil, ""
	}
	hasDBA, hasSec := compliancePresent(custom)
	if hasDBA && hasSec {
		return nil, ""
	}
	dba, sec, err := h.Store.ActiveDQLApproverNames()
	if err != nil {
		return nil, err.Error()
	}
	out := []store.ApproverStage{}
	if !hasDBA {
		if len(dba) == 0 {
			return nil, "未配置DBA审批人，" + dqlApproverConfigHint
		}
		out = append(out, store.ApproverStage{Title: "DBA审批", Approvers: dba})
	}
	if !hasSec {
		if len(sec) == 0 {
			return nil, "未配置安全审批人，" + dqlApproverConfigHint
		}
		out = append(out, store.ApproverStage{Title: "安全审批", Approvers: sec})
	}
	return out, ""
}

func compliancePresent(stages []store.ApproverStage) (dba, sec bool) {
	for _, st := range stages {
		hasDBA, hasSecurity := complianceStage(st.Title)
		dba = dba || hasDBA
		sec = sec || hasSecurity
	}
	return
}

// 模板补关和历史快照读取使用同一口径，混合标题不代表任一合规关。
func complianceStage(title string) (dba, security bool) {
	hasDBA := strings.Contains(strings.ToLower(title), "dba")
	hasSecurity := strings.Contains(title, "安全")
	return hasDBA && !hasSecurity, hasSecurity && !hasDBA
}

func canonicalName(name string, list []string) string {
	for _, n := range list {
		if strings.EqualFold(n, name) {
			return n
		}
	}
	return strings.TrimSpace(name)
}

func (h *TicketHandler) approverTargetsFromSubmit(req ticketSubmitReq) ([]approverTarget, string) {
	switch req.Type {
	case store.IssueTypeDML:
		targets, msg := h.dmlTargetsForIssue(&store.Issue{
			IssueType: req.Type, InstanceID: req.InstanceID, Domain: req.Domain, DBName: req.DBName, NeedRollback: req.NeedRollback,
		})
		if msg != "" {
			return nil, msg
		}
		out := make([]approverTarget, 0, len(targets))
		for _, t := range targets {
			out = append(out, approverTarget{InstanceID: t.InstanceID, DBName: t.DBName})
		}
		return out, ""
	case store.IssueTypeDDL:
		ids := submitInstanceIDs(req)
		shardDB := ddlShardDBEnabled(req.NeedRollback)
		shardPrefix := ddlShardDBPrefix(req.NeedRollback)
		out := make([]approverTarget, 0, len(ids))
		for _, id := range ids {
			lookup := strings.TrimSpace(req.DBName)
			if h.Store != nil {
				records, _ := h.Store.ListDatabases(id, "")
				lookup = resolveDbNameForApprover(id, req.DBName, records, shardDB, shardPrefix)
			}
			out = append(out, approverTarget{InstanceID: id, DBName: lookup})
		}
		return out, ""
	default:
		id := strings.TrimSpace(req.InstanceID)
		if id == "" {
			return nil, ""
		}
		return []approverTarget{{InstanceID: id, DBName: strings.TrimSpace(req.DBName)}}, ""
	}
}

// advanceApprovalFlow 通过当前级。advanced 为真表示还有下一级，工单保持待审批。
func advanceApprovalFlow(flow *store.ApprovalFlow, actor string) (advanced bool, passedTitle, nextTitle, nextAssignee string, err error) {
	if flow == nil || len(flow.Stages) == 0 {
		return false, "", "", "", fmt.Errorf("审批流程为空")
	}
	if flow.Current < 0 || flow.Current >= len(flow.Stages) {
		return false, "", "", "", fmt.Errorf("审批流程已结束")
	}
	cur := &flow.Stages[flow.Current]
	cur.ApprovedBy = strings.TrimSpace(actor)
	passedTitle = cur.Title
	if flow.Current >= len(flow.Stages)-1 {
		return false, passedTitle, "", "", nil
	}
	flow.Current++
	next := flow.Stages[flow.Current]
	return true, passedTitle, next.Title, next.Assignee, nil
}

func markApprovalFlowRejected(flow *store.ApprovalFlow, actor string) string {
	if flow == nil || flow.Current < 0 || flow.Current >= len(flow.Stages) {
		return ""
	}
	title := flow.Stages[flow.Current].Title
	flow.RejectedTitle = title
	flow.RejectedBy = strings.TrimSpace(actor)
	return title
}

func approvalFlowHistoryLine(text string) string {
	return text + " at=" + time.Now().UTC().Format(time.RFC3339)
}

// flowTransfer 更换当前级审核人。第一级仍要求是资源租户成员，由调用方再校验。
func flowTransfer(flow *store.ApprovalFlow, newAssignee string) (needTenantMember bool, msg string) {
	if flow == nil || flow.Current < 0 || flow.Current >= len(flow.Stages) {
		return false, "审批流程已结束"
	}
	stage := &flow.Stages[flow.Current]
	if !usernameInList(newAssignee, stage.Approvers) {
		return false, "审核人不在当前级别名单中"
	}
	stage.Assignee = canonicalName(newAssignee, stage.Approvers)
	return flow.Current == 0, ""
}
