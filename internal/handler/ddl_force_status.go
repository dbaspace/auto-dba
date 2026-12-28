package handler

import (
	"context"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"auto-dba/internal/middleware"
	"auto-dba/internal/store"
	"github.com/gin-gonic/gin"
)

type releaseEditRequest struct {
	Basis   string   `json:"basis"`
	Test    string   `json:"test"`
	Kind    string   `json:"kind"`
	Prod    string   `json:"prod"`
	Targets []string `json:"targets"`
	Reason  string   `json:"reason"`
	Value   string   `json:"value"`

	Tenant    string `json:"tenant_id"`
	RequestID string `json:"request_id"`
	Batch     bool   `json:"batch"`
	Confirmed bool   `json:"confirmed"`
	Evidence  string `json:"evidence"`
	Completed string `json:"completed"`
}

func forceSession(c *gin.Context, builtin bool) bool {
	return builtin && middleware.TenantID(c) != "" && (!middleware.ResourceOperator(c) || middleware.IsImpersonating(c))
}

// Protect missing tickets even when an old client sends an ordinary correction.
// The effective display status may already be an override.
func (r releaseRow) statusProtected() bool {
	return r.Removed || r.Closed || r.lastForced || r.missingProduction()
}

func (r releaseRow) missingProduction() bool {
	return r.Kind == "test" && !r.Referenced && len(r.TestTickets) == 1 &&
		r.TestTickets[0].Status == store.StatusExecuted && r.Change == nil && r.Intent == "" &&
		len(r.ProdTickets) == 0 && r.StatementTotal == 0 && r.ProdScope > 0 &&
		(r.Auto == awaitingProdTicket || r.Auto == "待核实")
}

func (b *releaseBoard) setForceRights(r *releaseRow, tenant string, admin, published bool) {
	r.CanForceStatus, r.CanResetForceStatus, r.ForceSwitch, r.ForceProtected, r.ResetAuto = false, false, false, false, ""
	if r.Removed || r.Closed || r.Restricted || !r.statusProtected() {
		return
	}
	r.ForceProtected = true
	if !admin || tenant == "" || r.Kind != "test" || r.Referenced || len(r.members) == 0 || !r.serviceTenantActive {
		return
	}
	t := r.members[0]
	if t.ID == "" || t.ID != r.TestTicketID || t.Status != store.StatusExecuted || !b.historyOwned(t, r.TenantID) {
		return
	}
	if r.TenantID != tenant {
		r.ForceSwitch = true
		return
	}
	// Always allow undo of a previous forced conclusion for the original
	// test, including after a production link or evidence change.
	r.CanResetForceStatus = r.lastForced
	if r.missingProduction() && !r.forceBlocked && !published && !b.blockedHistory[t.ID] &&
		len(r.members) == 1 && r.TestTickets[0].TicketID == t.ID && !r.TestTickets[0].Restricted && r.ProdDone == 0 {
		r.CanForceStatus = true
		r.CanResetForceStatus = r.lastOverride
	}
	if r.CanResetForceStatus {
		r.ResetAuto = r.autoBeforeReview
	}
}

func (h *TicketHandler) applyForceRights(ctx context.Context, b *releaseBoard, tid string, admin bool) error {
	var ids []string
	for i := range b.Data {
		r := &b.Data[i]
		if admin && !r.Restricted && r.TenantID == tid && r.statusProtected() {
			ids = append(ids, r.TestTicketID)
		}
	}
	used, err := h.Store.PublishedDDLTests(ctx, ids)
	if err != nil {
		return err
	}
	for i := range b.Data {
		r := &b.Data[i]
		if r.HistoryLink && used[r.TestTicketID] {
			r.HistoryLink = false
			r.HistoryHint = "该测试工单已有发布占用，不能补关联其他生产单"
		}
		b.setForceRights(r, tid, admin, used[r.TestTicketID])
	}
	return nil
}

func (req *releaseEditRequest) validForce() bool {
	req.Reason = strings.TrimSpace(req.Reason)
	req.Evidence = strings.TrimSpace(req.Evidence)
	req.Completed = strings.TrimSpace(req.Completed)
	if !req.Confirmed || req.Test == "" || req.Tenant == "" || len(req.Basis) != 64 || len(req.RequestID) != 32 ||
		req.Reason == "" || len(req.Reason) > 1000 || len(req.Evidence) > 1000 || len(req.Completed) > 1000 ||
		strings.ContainsRune(req.Reason+req.Evidence+req.Completed, 0) || req.Prod != "" || len(req.Targets) > 0 {
		return false
	}
	if _, err := hex.DecodeString(req.RequestID); err != nil {
		return false
	}
	if req.Kind == "force_status_reset" {
		return !req.Batch && req.Value == "" && req.Evidence == "" && req.Completed == ""
	}
	if req.Kind != "force_status" {
		return false
	}
	switch req.Value {
	case "已上线":
		return req.Evidence != "" && req.Completed == ""
	case "部分执行":
		return req.Evidence != "" && req.Completed != ""
	case "未上线", "待核实":
		return req.Completed == ""
	}
	return false
}

func (req releaseEditRequest) forceEvent(a store.TicketReviewActor, b *releaseBoard) (store.DDLEvent, int64, bool) {
	f := &store.ForcedStatus{ActorID: a.UserID, RequestID: req.RequestID, Digest: releaseHash(req),
		WorkingTenant: a.TenantID, Evidence: req.Evidence, Completed: req.Completed, Batch: req.Batch}
	e := store.DDLEvent{Actor: a.Username, TenantID: a.TenantID, TestID: req.Test, Reason: req.Reason, ForceStatus: f}
	for i := range b.Data {
		r := &b.Data[i]
		if r.TestTicketID != req.Test || r.TenantID != a.TenantID || req.Tenant != a.TenantID || req.Basis != r.Basis {
			continue
		}
		// The transaction checks external references again under the source tenant lock.
		b.setForceRights(r, a.TenantID, true, false)
		if req.Kind == "force_status_reset" {
			if !r.CanResetForceStatus {
				break
			}
			e.Kind, e.Value = "status_reset", r.autoBeforeReview
		} else {
			if !r.CanForceStatus || req.Value == r.status() || (req.Batch && r.Override != "") {
				break
			}
			e.Kind, e.Value = "status_override", req.Value
			f.StableBasis = r.forceEvidence
		}
		f.OriginalTenant, f.Version, f.Auto, f.Total = r.TenantID, r.members[0].CurrentVersionNo, r.Auto, r.ProdScope
		e.Done = r.ProdDone
		r.annotateEvent(&e)
		return e, r.seq, true
	}
	return e, 0, false
}

func (h *TicketHandler) editForcedStatus(c *gin.Context, req releaseEditRequest) {
	a := middleware.ReviewActor(c)
	if !forceSession(c, historyAdmin(c, h.Store)) || a.TenantID != req.Tenant {
		c.JSON(403, gin.H{"message": "请使用内置 admin 在工单原租户操作"})
		return
	}
	if !req.validForce() {
		c.JSON(400, gin.H{"message": "请核对目标状态、原因、发布依据、完成范围及确认信息"})
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 30*time.Second)
	defer cancel()
	revision, err := h.Store.BoardRevision(ctx, a.TenantID)
	if err != nil {
		c.JSON(500, gin.H{"message": "读取看板修订失败"})
		return
	}
	b, err := h.buildReleaseBoard(ctx, a.TenantID, "", req.Test)
	if err != nil {
		c.JSON(409, gin.H{"message": "无法重新核对变更，请刷新后重试"})
		return
	}
	e, seq, ok := req.forceEvent(a, b)
	if !ok {
		revision = ""
	}
	err = h.Store.SaveForcedStatus(ctx, a, revision, seq, e)
	switch {
	case errors.Is(err, store.ErrForceStatusDenied):
		c.JSON(403, gin.H{"message": err.Error()})
	case errors.Is(err, store.ErrReleaseChanged):
		c.JSON(409, gin.H{"message": "工单、目标或修正资格已变化，请刷新后重新核对"})
	case err != nil:
		c.JSON(500, gin.H{"message": "保存强制修正记录失败"})
	default:
		c.JSON(200, gin.H{"ok": true})
	}
}
