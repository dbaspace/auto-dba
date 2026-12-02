package handler

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"auto-dba/internal/middleware"
	"auto-dba/internal/store"
)

const dqlApproverConfigHint = "请到「配置中心 → 基础设置 → 敏感数据脱敏 → 导出审批人」配置"

func (h *GlobalArgHandler) GetDQLApprovers(c *gin.Context) {
	if h == nil || h.Store == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": "存储不可用"})
		return
	}
	dba, sec, err := h.Store.ActiveDQLApproverNames()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	if dba == nil {
		dba = []string{}
	}
	if sec == nil {
		sec = []string{}
	}
	body := gin.H{"dba": dba, "security": sec}
	if c.Query("catalog") == "1" {
		users, err := h.activeUserOptions()
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
			return
		}
		body["users"] = users
	}
	c.JSON(http.StatusOK, gin.H{"data": body})
}

func (h *GlobalArgHandler) PutDQLApprovers(c *gin.Context) {
	if h == nil || h.Store == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": "存储不可用"})
		return
	}
	var req struct {
		DBA      []string `json:"dba"`
		Security []string `json:"security"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "参数无效"})
		return
	}
	saved, err := h.Store.SaveDQLApprovalSettings(req.DBA, req.Security, middleware.Username(c))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	dba, sec := saved.DBAApprovers, saved.SecurityApprovers
	if dba == nil {
		dba = []string{}
	}
	if sec == nil {
		sec = []string{}
	}
	c.JSON(http.StatusOK, gin.H{"data": gin.H{"dba": dba, "security": sec}})
}

type dqlUserOption struct {
	Username    string `json:"username"`
	DisplayName string `json:"display_name"`
}

func (h *GlobalArgHandler) activeUserOptions() ([]dqlUserOption, error) {
	list, err := h.Store.ListUsers()
	if err != nil {
		return nil, err
	}
	out := make([]dqlUserOption, 0, len(list))
	for i := range list {
		u := &list[i]
		if strings.TrimSpace(u.Username) == "" || u.IsLoginBlocked() {
			continue
		}
		out = append(out, dqlUserOption{Username: u.Username, DisplayName: u.DisplayName})
	}
	return out, nil
}

func dqlNamedApproverError(label string, list []string, name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("请选择%s", label)
	}
	if len(list) == 0 {
		return fmt.Errorf("未配置%s，%s", label, dqlApproverConfigHint)
	}
	if !usernameInList(name, list) {
		return fmt.Errorf("%s不在导出审批人名单中", label)
	}
	return nil
}

func (h *TicketHandler) dqlPhaseDenyMessage(it *store.Issue) string {
	if it == nil || it.IssueType != store.IssueTypeDQL {
		return ""
	}
	phase := store.DQLReviewPhase(it.NeedRollback, it.AssignedTo, it.Status)
	if phase != "dba" && phase != "security" {
		return ""
	}
	label := "DBA"
	if phase == "security" {
		label = "安全"
	}
	who := fmt.Sprintf("仅%s审批关的导出审批人、平台管理员或全局审核白名单可审批", label)
	ex, err := parseDQLApprovalExtra(it.NeedRollback)
	if err == nil && ex != nil && ex.RowCount > dqlPlainApprovalRows {
		return "导出超过500行，" + who
	}
	return who
}

func (h *TicketHandler) validateDQLPhaseTransfer(it *store.Issue, newAssignee string) string {
	if h == nil || h.Store == nil || it == nil {
		return ""
	}
	ex, err := parseDQLApprovalExtra(it.NeedRollback)
	if err != nil {
		return err.Error()
	}
	if ex == nil || !ex.needsMultiStep() {
		return ""
	}
	ex.normalizePhase(it.AssignedTo, it.Status)
	label := ""
	switch ex.Phase {
	case dqlPhaseDBA:
		label = "DBA审批人"
	case dqlPhaseSecurity:
		label = "安全审批人"
	default:
		return ""
	}
	dba, sec, err := h.Store.ActiveDQLApproverNames()
	if err != nil {
		return err.Error()
	}
	list := dba
	if ex.Phase == dqlPhaseSecurity {
		list = sec
	}
	if err := dqlNamedApproverError(label, list, newAssignee); err != nil {
		return err.Error()
	}
	return ""
}

func (h *TicketHandler) requireDQLSubmitApprovers(dbaName, secName string) error {
	if h == nil || h.Store == nil {
		return errors.New("存储不可用")
	}
	dba, sec, err := h.Store.ActiveDQLApproverNames()
	if err != nil {
		return err
	}
	if err := dqlNamedApproverError("DBA审批人", dba, dbaName); err != nil {
		return err
	}
	return dqlNamedApproverError("安全审批人", sec, secName)
}
