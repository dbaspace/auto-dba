package handler

import (
	"fmt"
	"strings"

	"auto-dba/internal/middleware"
	"auto-dba/internal/srcluster"
	"auto-dba/internal/store"
	"github.com/gin-gonic/gin"
)

func (h *SrClusterHandler) FEOperation(c *gin.Context) {
	cl, err := resolveSrClusterInTenant(h.Store, c, c.Param("id"))
	if err != nil || cl == nil {
		c.JSON(404, gin.H{"message": "集群不存在"})
		return
	}
	n, err := h.Store.GetSrNode(c.Param("nodeId"))
	if err != nil || n == nil || n.ClusterID != cl.ID || n.Component != "fe" {
		c.JSON(404, gin.H{"message": "FE 不存在"})
		return
	}
	var req struct {
		Action  string `json:"action"`
		ID      string `json:"maintenance_id"`
		Minutes int    `json:"minutes"`
	}
	if err = c.ShouldBindJSON(&req); err != nil {
		c.JSON(400, gin.H{"message": "参数无效"})
		return
	}
	eng := h.eng()
	switch req.Action {
	case "remove_node", store.SrMaintenanceEnter:
		p, x := eng.PrecheckFE(c.Request.Context(), cl, n, req.Action)
		if x != nil {
			c.JSON(400, gin.H{"message": x.Error(), "data": p})
			return
		}
		c.JSON(200, gin.H{"data": p})
	case store.SrMaintenanceEnd, "extend":
		m, x := h.Store.ActiveSrMaintenance(cl.ID)
		if x != nil || m == nil || m.ID != req.ID || m.NodeID != n.ID {
			c.JSON(409, gin.H{"message": "维护已结束或记录不匹配"})
			return
		}
		who := middleware.Username(c)
		var id string
		if req.Action == "extend" {
			if req.Minutes < 1 || req.Minutes > 1440 {
				c.JSON(400, gin.H{"message": "延期时长须为 1 至 1440 分钟"})
				return
			}
			err = h.Store.ExtendSrMaintenance(m.ID, who, req.Minutes)
		} else {
			id, err = eng.StartMaintenance(n, who, srcluster.MaintenanceRequest{ID: m.ID, Host: m.Host})
		}
		if err != nil {
			c.JSON(409, gin.H{"message": err.Error()})
			return
		}
		c.JSON(200, gin.H{"data": gin.H{"change_id": id}})
	default:
		c.JSON(400, gin.H{"message": "操作无效"})
	}
}

func maintenanceInput(body map[string]any, reason string) (int, error) {
	minutes, _ := body["minutes"].(float64)
	if minutes < 1 || minutes > 1440 || float64(int(minutes)) != minutes || strings.TrimSpace(reason) == "" || body["confirmed"] != true {
		return 0, fmt.Errorf("请填写维护原因、1 至 1440 分钟的时长，并确认流量及维护风险")
	}
	return int(minutes), nil
}
