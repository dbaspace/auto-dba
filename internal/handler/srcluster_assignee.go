package handler

import (
	"auto-dba/internal/store"
	"fmt"
	"github.com/gin-gonic/gin"
	"strings"
)

func srScaling(action string) bool {
	return action == "repair_jdk" || action == "add_node" || action == "remove_node" || action == "restore_node"
}

type srReviewer struct {
	Name   string `json:"username"`
	Source string `json:"source"`
}

func (h *SrClusterHandler) scalingReviewers() ([]srReviewer, error) {
	raw, err := h.Store.GetGlobalArg(store.ArgIssueGlobalApproverWhitelist)
	if err != nil {
		return nil, err
	}
	resources := ResourceApplyHandler{Store: h.Store}
	members, err := resources.listDBATenantMemberUsernames()
	if err != nil {
		return nil, err
	}
	white := store.ParseApproverWhitelist(raw)
	names := mergeUsernameLists([]string{"admin"}, white, members)
	sources := map[string]string{}
	for _, name := range white {
		sources[strings.ToLower(name)] = "全局审核白名单"
	}
	sources["admin"] = "系统管理员"
	out := make([]srReviewer, 0, len(names))
	for _, name := range names {
		u, err := h.Store.GetUserByUsernameFold(name)
		if err != nil {
			return nil, err
		}
		if u == nil || u.IsLoginBlocked() {
			continue
		}
		name = u.Username
		source := sources[strings.ToLower(name)]
		if source == "" {
			source = "DBA 租户"
		}
		out = append(out, srReviewer{name, source})
	}
	return out, nil
}

func (h *SrClusterHandler) ScalingApprovers(c *gin.Context) {
	list, err := h.scalingReviewers()
	if err != nil {
		c.JSON(500, gin.H{"message": err.Error()})
		return
	}
	c.JSON(200, gin.H{"data": list})
}

func (h *SrClusterHandler) scalingAssignee(name string) (string, error) {
	if strings.TrimSpace(name) == "" {
		name, _ = h.Store.GetGlobalArg("sync_default_approver")
	}
	if strings.TrimSpace(name) == "" {
		return "", fmt.Errorf("请选择扩缩容审批人")
	}
	pool, err := h.scalingReviewers()
	if err != nil {
		return "", err
	}
	for _, a := range pool {
		if strings.EqualFold(a.Name, strings.TrimSpace(name)) {
			return a.Name, nil
		}
	}
	return "", fmt.Errorf("扩缩容审批人须为可登录的 admin、全局审核白名单用户或 DBA 租户活跃成员")
}
