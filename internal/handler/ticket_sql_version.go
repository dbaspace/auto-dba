package handler

import (
	"log"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"auto-dba/internal/middleware"
	"auto-dba/internal/store"
	"auto-dba/internal/ticketver"
)

func (h *TicketHandler) SQLVersions(c *gin.Context) {
	it, err := h.loadIssueForActor(c, c.Param("id"))
	if err != nil || it == nil {
		c.JSON(http.StatusNotFound, gin.H{"message": "工单不存在"})
		return
	}
	if !store.IssueHasSQLVersion(it.IssueType) {
		c.JSON(http.StatusOK, gin.H{"data": []any{}})
		return
	}
	rows, err := h.Store.ListIssueSQLVersions(it.ID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	if len(rows) == 0 {
		land := store.VersionLandNone
		review := store.VersionReviewNone
		if it.Status == store.StatusExecuted {
			land = store.VersionLandDone
		}
		if it.Status == store.StatusApproved || it.Status == store.StatusExecuted || it.Status == store.StatusRunning || it.Status == store.StatusFailed {
			review = store.VersionReviewApproved
		}
		rows = []store.IssueSQLVersion{{
			VersionNo: 1, SQLContent: it.SQLContent, Virtual: true,
			ReviewStatus: review, LandStatus: land, Submitter: it.Submitter,
			RawSHA: ticketver.RawSHA(it.SQLContent),
		}}
	}
	out := make([]gin.H, 0, len(rows))
	for i, row := range rows {
		item := gin.H{
			"version_no": row.VersionNo, "sql_content": row.SQLContent, "raw_sha": row.RawSHA,
			"logical_sha": row.LogicalSHA, "review_status": row.ReviewStatus, "land_status": row.LandStatus,
			"submitter": row.Submitter, "created_at": row.CreatedAt, "virtual": row.Virtual,
			"current": it.CurrentVersionNo == row.VersionNo || (it.CurrentVersionNo == 0 && row.Virtual),
		}
		if i > 0 {
			item["diff_from_prev"] = ticketver.AdjacentDiff(rows[i-1].SQLContent, row.SQLContent)
		}
		out = append(out, item)
	}
	c.JSON(http.StatusOK, gin.H{"data": out, "current_version_no": it.CurrentVersionNo})
}

func (h *TicketHandler) Revise(c *gin.Context) {
	it, err := h.loadIssueForActor(c, c.Param("id"))
	if err != nil || it == nil {
		c.JSON(http.StatusNotFound, gin.H{"message": "工单不存在"})
		return
	}
	if !store.IssueHasSQLVersion(it.IssueType) {
		c.JSON(http.StatusBadRequest, gin.H{"message": "该工单类型不保留 SQL 版本"})
		return
	}
	user := middleware.Username(c)
	if !strings.EqualFold(strings.TrimSpace(it.Submitter), user) {
		c.JSON(http.StatusForbidden, gin.H{"message": "只有提交人可以在驳回后修改"})
		return
	}
	switch it.Status {
	case store.StatusRejected:
	case store.StatusPending, store.StatusApproved, store.StatusRunning, store.StatusExecuted, store.StatusCanceled:
		c.JSON(http.StatusBadRequest, gin.H{"message": "只有驳回后的工单可以改 SQL 再提交"})
		return
	default:
		c.JSON(http.StatusBadRequest, gin.H{"message": "只有驳回后的工单可以改 SQL 再提交"})
		return
	}
	var body ticketSubmitReq
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "参数错误"})
		return
	}
	if strings.TrimSpace(body.SQLContent) == "" {
		body.SQLContent = it.SQLContent
	}
	if strings.TrimSpace(body.NeedRollback) == "" {
		body.NeedRollback = it.NeedRollback
	}
	if strings.TrimSpace(body.InstanceID) == "" {
		body.InstanceID = it.InstanceID
	}
	if strings.TrimSpace(body.Domain) == "" {
		body.Domain = it.Domain
	}
	if strings.TrimSpace(body.DatabaseID) == "" {
		body.DatabaseID = it.DatabaseID
	}
	if strings.TrimSpace(body.DBName) == "" {
		body.DBName = it.DBName
	}
	if strings.TrimSpace(body.Description) == "" {
		body.Description = it.Description
	}
	body.Type = it.IssueType
	oldSnap := ticketver.CanonicalTarget(it.InstanceID, it.Domain, it.DatabaseID, it.DBName, it.NeedRollback)
	newSnap := ticketver.CanonicalTarget(body.InstanceID, body.Domain, body.DatabaseID, body.DBName, body.NeedRollback)
	if strings.TrimSpace(body.SQLContent) == strings.TrimSpace(it.SQLContent) && oldSnap == newSnap {
		if body.Description != it.Description {
			if err := h.Store.UpdateIssueDescription(it.ID, body.Description); err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
				return
			}
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "message": "内容未变，未生成新版本", "current_version_no": it.CurrentVersionNo})
		return
	}
	if it.IssueType == store.IssueTypeDDL {
		next := *it
		next.InstanceID = body.InstanceID
		next.NeedRollback = body.NeedRollback
		for _, item := range []*store.Issue{it, &next} {
			prod, err := h.productionDDL(item)
			if err != nil || prod {
				c.JSON(400, gin.H{"message": "生产 DDL 不能直接修改 SQL 或目标，请取消原单后按当前租户要求重新建单"})
				return
			}
		}
	}
	skipSchema := ddlShardSkipSchema(body.NeedRollback)
	res := h.checkTicketSQL(body.SQLContent, body.Type, body.DBType, body.InstanceID, body.DBName, skipSchema, body.Domain)
	if body.Type == store.IssueTypeDDL {
		sources := ddlSourcesFromRollback(body.NeedRollback, body.InstanceID, body.Domain)
		res = h.confirmStarRocksDDLTables(res, body.Type, body.DBType, body.SQLContent, body.DBName, body.InstanceID, skipSchema, sources)
		res = h.confirmPostgresDDLTables(c.Request.Context(), res, body.Type, body.DBType, body.SQLContent, body.DBName, body.InstanceID, skipSchema, sources)
	}
	if !res.OK {
		c.JSON(http.StatusBadRequest, gin.H{"message": "SQL 校验未通过", "details": res})
		return
	}
	if body.Type == store.IssueTypeDQL {
		if err := h.prepareDQLSubmit(c, &body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
			return
		}
	}
	var reviewer string
	var approvalFlow string
	if store.IssueTypeUsesApproverTemplate(body.Type) {
		targets, msg := h.approverTargetsFromSubmit(body)
		if msg != "" {
			c.JSON(http.StatusBadRequest, gin.H{"message": msg})
			return
		}
		picks := body.ApprovalAssignees
		if len(picks) == 0 && strings.TrimSpace(body.reviewer()) != "" {
			picks = []string{body.reviewer()}
		}
		var extra *dqlStageExtra
		if body.Type == store.IssueTypeDQL {
			extra = &dqlStageExtra{Over: body.RowCount > dqlPlainApprovalRows, Plain: body.NeedSensitive && !body.EncryptExport}
		}
		flow, msg := h.buildSubmitApprovalFlow(body.Type, targets, picks, extra)
		if msg != "" {
			c.JSON(http.StatusBadRequest, gin.H{"message": msg})
			return
		}
		if flow != nil {
			raw, encErr := store.EncodeApprovalFlow(flow)
			if encErr != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"message": encErr.Error()})
				return
			}
			reviewer = flow.Stages[0].Assignee
			approvalFlow = raw
		}
	}
	if reviewer == "" {
		reviewer = body.reviewer()
	}
	if reviewer == "" {
		reviewer = it.AssignedTo
	}
	if err := h.alignRevisedDDLService(c, it, body); err != nil {
		status := http.StatusInternalServerError
		if _, ok := err.(errString); ok {
			status = http.StatusBadRequest
		}
		c.JSON(status, gin.H{"message": err.Error()})
		return
	}
	if err := h.Store.ReviseIssueSQL(it, body.SQLContent, body.NeedRollback, body.Description, body.InstanceID, body.Domain, body.DatabaseID, body.DBName, reviewer, approvalFlow,
		ticketver.RawSHA(body.SQLContent),
		ticketver.LogicalSHA(body.Type, body.SQLContent, body.NeedRollback),
		newSnap,
		ticketver.LogicalSHA(it.IssueType, it.SQLContent, it.NeedRollback),
		oldSnap); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	it.Status = store.StatusPending
	NotifyIssueCreatedAsync(h.Store, h.Secret, it)
	c.JSON(http.StatusOK, gin.H{"ok": true, "data": it, "message": "已生成新版本并重新提交"})
}

func (h *TicketHandler) noteDDLRevision(it *store.Issue, instanceID, dbName string) {
	if h == nil || h.Store == nil || it == nil || it.IssueType != store.IssueTypeDDL {
		return
	}
	dbID := ""
	if db, err := h.Store.FindDatabase(instanceID, dbName); err != nil {
		log.Printf("DDL revision lookup ticket=%s instance=%s db=%s: %v", it.TicketNo, instanceID, dbName, err)
	} else if db != nil {
		dbID = db.ID
	}
	if err := h.Store.InsertDBRevision(it, instanceID, dbID, dbName, ticketver.LogicalSHA(it.IssueType, it.SQLContent, it.NeedRollback)); err != nil {
		log.Printf("DDL revision write ticket=%s version=%d instance=%s db=%s: %v", it.TicketNo, it.CurrentVersionNo, instanceID, dbName, err)
	}
}

func (h *TicketHandler) bindExecutableSQL(it *store.Issue) error {
	if h == nil || h.Store == nil || it == nil || !store.IssueHasSQLVersion(it.IssueType) {
		return nil
	}
	sql, err := h.Store.ExecutableSQL(it)
	if err != nil {
		return err
	}
	if strings.TrimSpace(sql) != "" {
		it.SQLContent = sql
	}
	return nil
}
