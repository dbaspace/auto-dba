package handler

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"auto-dba/internal/cdc"
	"auto-dba/internal/dbmig"
	"auto-dba/internal/store"
)

// UpdateTargetEndpoint 修改目标端绑定地址：只能选目标实例登记过的地址，连通后写根任务及其子任务；reset 恢复实例默认地址。
func (h *CDCHandler) UpdateTargetEndpoint(c *gin.Context) {
	t, err := h.Store.GetCDCInTenant(c.Param("id"), effectiveListTenantID(h.Store, c))
	if err != nil || t == nil {
		c.JSON(http.StatusNotFound, gin.H{"message": "任务不存在"})
		return
	}
	root := h.cdcRootTask(t)
	if root.TaskType != "init" {
		c.JSON(http.StatusBadRequest, gin.H{"message": "请到初始化任务上修改目标端"})
		return
	}
	if root.Status == store.StatusPending || root.ApprovalStatus == store.StatusPending {
		c.JSON(http.StatusBadRequest, gin.H{"message": "待审批任务不能修改目标端"})
		return
	}
	var req struct {
		Host  string `json:"host"`
		Port  int    `json:"port"`
		Reset bool   `json:"reset"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "参数错误"})
		return
	}
	if strings.TrimSpace(root.TargetID) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"message": "目标实例未登记，无法修改地址"})
		return
	}
	inst, err := resolveTaskInstance(h.Store, c, root, root.TargetID)
	if err != nil || inst == nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "目标实例不存在"})
		return
	}
	extra := cdcExtraMap(root.Description)
	before := cdc.TaskTargetInstance(inst, extra)
	beforeAddr := before.Host + ":" + strconv.Itoa(before.Port)

	host, port := strings.TrimSpace(req.Host), req.Port
	if req.Reset {
		host, port = strings.TrimSpace(inst.Host), inst.Port
	} else {
		if host == "" {
			c.JSON(http.StatusBadRequest, gin.H{"message": "地址不能为空"})
			return
		}
		if port <= 0 || port > 65535 {
			c.JSON(http.StatusBadRequest, gin.H{"message": "端口无效"})
			return
		}
		if !cdc.InstanceHasEndpoint(inst, host) {
			c.JSON(http.StatusBadRequest, gin.H{"message": "地址 " + host + " 不属于目标实例 " + inst.Name + "，请先在实例上登记该域名"})
			return
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), 30*time.Second)
		defer cancel()
		probe := *inst
		probe.Host, probe.Port = host, port
		db, err := dbmig.OpenInstance(ctx, &probe, h.Secret, root.TargetDB)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"message": "新地址连通失败: " + err.Error()})
			return
		}
		db.Close()
	}

	fields := map[string]string{"target_host": host, "target_port": strconv.Itoa(port), "target_host_bound": "1"}
	if req.Reset {
		fields["target_host_bound"] = ""
	}
	tasks := []*store.CDCTask{root}
	if children, err := h.Store.ListCDCByParentID(root.ID, ""); err == nil {
		for i := range children {
			if id := strings.TrimSpace(children[i].TargetID); id != "" && id != root.TargetID {
				continue
			}
			tasks = append(tasks, &children[i])
		}
	}
	op, _ := cdcRequestActor(c)
	afterAddr := host + ":" + strconv.Itoa(port)
	msg := "用户 " + op + " 修改目标端地址 " + beforeAddr + " → " + afterAddr
	if req.Reset {
		msg = "用户 " + op + " 将目标端地址恢复为实例默认 " + afterAddr + "（原 " + beforeAddr + "）"
	}
	for _, task := range tasks {
		if err := cdc.WriteTaskExtraFields(h.Store, task, fields); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"message": "写回任务失败: " + err.Error()})
			return
		}
	}
	_ = h.Store.InsertCDCLog(&store.CDCSyncLog{TaskID: root.ID, Level: "INFO", Step: "manual", Operator: op, Message: msg})
	out := "已修改目标端地址为 " + afterAddr
	if req.Reset {
		out = "已恢复实例默认地址 " + afterAddr
	}
	c.JSON(http.StatusOK, gin.H{"message": out})
}
