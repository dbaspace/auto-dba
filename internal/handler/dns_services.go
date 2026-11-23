package handler

import (
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"auto-dba/internal/dbdeploy"
	"auto-dba/internal/middleware"
)

// serviceView 一条已关联到 DNS 管理的服务。Source 为 deploy（本平台部署）或 adopt（接管）。
type serviceView struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Source      string     `json:"source"`
	Status      string     `json:"status"`
	Listen      string     `json:"listen"`
	Upstream    string     `json:"upstream"`
	Port        int        `json:"port"`
	NodeCount   int        `json:"node_count"`
	OnlineCount int        `json:"online_count"`
	DBConnected bool       `json:"db_connected"`
	Remark      string     `json:"remark"`
	CreatedBy   string     `json:"created_by"`
	CreatedAt   string     `json:"created_at"`
	Nodes       []nodeView `json:"nodes"`
}

// buildServices 按服务分组节点；没有归属的心跳节点作为未接管返回。
func buildServices(svcs []dbdeploy.DNSService, views []nodeView) ([]serviceView, []nodeView) {
	out := make([]serviceView, 0, len(svcs))
	idx := map[string]int{}
	for _, s := range svcs {
		src := "deploy"
		if s.Options.Adopted {
			src = "adopt"
		}
		idx[s.Cluster.ID] = len(out)
		out = append(out, serviceView{
			ID: s.Cluster.ID, Name: s.Cluster.Name, Source: src, Status: s.Cluster.Status,
			Listen: s.Options.Listen, Upstream: s.Options.Upstream, Port: s.Port, NodeCount: len(s.Nodes),
			Remark: s.Cluster.Remark, CreatedBy: s.Cluster.CreatedBy, CreatedAt: s.Cluster.CreatedAt, Nodes: []nodeView{},
		})
	}
	unmanaged := []nodeView{}
	for _, v := range views {
		i, ok := idx[v.ClusterID]
		if !v.Deployed || !ok {
			unmanaged = append(unmanaged, v)
			continue
		}
		sv := &out[i]
		sv.Nodes = append(sv.Nodes, v)
		if v.UpdatedTime > 0 {
			sv.DBConnected = true
			if v.Online {
				sv.OnlineCount++
			}
		}
	}
	return out, unmanaged
}

// ListServices GET /dns/services 已关联的 DNS 服务，以及尚未接管的心跳节点。
func (h *DNSHandler) ListServices(c *gin.Context) {
	st, ok := h.with(c)
	if !ok {
		return
	}
	beats, err := st.ListNodes(c.Request.Context(), time.Now().Unix())
	if err != nil {
		h.fail(c, err)
		return
	}
	var svcs []dbdeploy.DNSService
	if h.Engine != nil {
		if svcs, err = h.Engine.ListDNSServices(); err != nil {
			h.fail(c, err)
			return
		}
	}
	list, unmanaged := buildServices(svcs, joinNodes(beats, h.linkedNodes()))
	c.JSON(http.StatusOK, gin.H{"data": list, "unmanaged": unmanaged})
}

// AdoptService POST /dns/services/adopt 接管已有 DNS。DNS 管理与集群部署共用这个处理函数。
func (h *DNSHandler) AdoptService(c *gin.Context) {
	adoptDNS(c, h.Engine)
}

// ReleaseService DELETE /dns/services/:id 解除接管。
func (h *DNSHandler) ReleaseService(c *gin.Context) {
	if h.Engine == nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "集群部署未启用"})
		return
	}
	if err := h.Engine.ReleaseDNS(c.Param("id")); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// AdoptDNS POST /db-deploy/dns/adopt 集群部署 DNS 页的「接管已有」。
func (h *DbDeployHandler) AdoptDNS(c *gin.Context) {
	adoptDNS(c, h.eng())
}

func adoptDNS(c *gin.Context, eng *dbdeploy.Engine) {
	if eng == nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "集群部署未启用"})
		return
	}
	var in dbdeploy.AdoptDNSInput
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	cl, err := eng.AdoptDNS(c.Request.Context(), in, strings.TrimSpace(middleware.TenantID(c)), actorOfDb(c))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": cl})
}
