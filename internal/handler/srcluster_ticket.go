package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"auto-dba/internal/middleware"
	"auto-dba/internal/srcluster"
	"auto-dba/internal/store"
	"auto-dba/internal/ticketexec"
)

// SrClusterTicketPayload 存于 Issue.SQLContent。
type SrClusterTicketPayload struct {
	JDKPlan      string                      `json:"jdk_plan,omitempty"`
	Approval     *srcluster.TwoVoterApproval `json:"two_voter_approval,omitempty"`
	Host         string                      `json:"host,omitempty"`
	Environment  string                      `json:"environment,omitempty"`
	Role         string                      `json:"role,omitempty"`
	Minutes      int                         `json:"minutes,omitempty"`
	Check        *srcluster.FECheck          `json:"fe_check,omitempty"`
	ClusterID    string                      `json:"cluster_id"`
	ClusterName  string                      `json:"cluster_name"`
	Action       string                      `json:"action"`
	NodeID       string                      `json:"node_id,omitempty"`
	ForceDrop    bool                        `json:"force_drop,omitempty"`
	ReleaseID    string                      `json:"release_id,omitempty"`
	Node         *store.SrNode               `json:"node,omitempty"`
	SoftwareBase string                      `json:"software_base,omitempty"`
}

func validSrClusterTicketAction(a string) bool {
	switch strings.ToLower(strings.TrimSpace(a)) {
	case "repair_jdk", "add_node", "cluster_reinit", "upgrade", "remove_node", "restore_node", store.SrMaintenanceEnter:
		return true
	default:
		return false
	}
}

func srClusterActionLabel(a string) string {
	switch strings.ToLower(strings.TrimSpace(a)) {
	case "repair_jdk":
		return "修复 FE 主机 JDK"
	case "add_node":
		return "添加/加入节点"
	case "cluster_reinit":
		return "重新初始化"
	case "upgrade":
		return "升级"
	case store.SrMaintenanceEnter:
		return "FE 临时维护"
	case "remove_node":
		return "下线节点"
	case "restore_node":
		return "恢复节点"
	default:
		return a
	}
}

// CreateTicket POST /sr-cluster/tickets — 高危操作走审批，审批后 ExecuteSrClusterTicket。
func (h *SrClusterHandler) CreateTicket(c *gin.Context) {
	var req struct {
		ClusterID   string          `json:"cluster_id"`
		Action      string          `json:"action"`
		AssignedTo  string          `json:"assigned_to"`
		Description string          `json:"description"`
		Payload     json.RawMessage `json:"payload"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	action := strings.ToLower(strings.TrimSpace(req.Action))
	if !validSrClusterTicketAction(action) {
		c.JSON(http.StatusBadRequest, gin.H{"message": "不支持的操作类型"})
		return
	}
	clusterID := strings.TrimSpace(req.ClusterID)
	cl, err := h.Store.GetSrClusterInTenant(clusterID, effectiveListTenantID(h.Store, c))
	if err != nil || cl == nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "集群不存在"})
		return
	}

	var body map[string]any
	_ = json.Unmarshal(req.Payload, &body)
	if body == nil {
		body = map[string]any{}
	}

	tp := SrClusterTicketPayload{
		ClusterID:   cl.ID,
		ClusterName: cl.Name,
		Environment: cl.Environment,
		Action:      action,
	}

	switch action {
	case "repair_jdk":
		id, _ := body["node_id"].(string)
		n, x := h.Store.GetSrNode(id)
		if x != nil || n == nil || n.ClusterID != cl.ID || n.Component != "fe" {
			c.JSON(400, gin.H{"message": "目标 FE 不存在"})
			return
		}
		plan, x := h.eng().JDKRepairPlan(c.Request.Context(), cl, n)
		if x != nil {
			c.JSON(409, gin.H{"message": x.Error()})
			return
		}
		tp.Node = n
		tp.Host = n.Host
		tp.NodeID = id
		tp.JDKPlan = plan + "。会切换目标主机系统 Java 和 javac，影响同机服务，不重启 FE。"
	case "add_node":
		var added *store.SrNode
		nodeID, _ := body["node_id"].(string)
		nodeID = strings.TrimSpace(nodeID)
		if nodeID != "" {
			n, err := h.Store.GetSrNode(nodeID)
			if err != nil || n == nil || n.ClusterID != cl.ID {
				c.JSON(http.StatusBadRequest, gin.H{"message": "节点不存在或不属于该集群"})
				return
			}
			if n.Component == "fe" {
				if _, x := h.eng().PrecheckFE(c.Request.Context(), cl, n, action); x != nil {
					c.JSON(400, gin.H{"message": x.Error()})
					return
				}
			}
			added = n
			tp.NodeID = nodeID
		} else {
			n, softBase, err := parseSrAddNodePayload(cl, body)
			if err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
				return
			}
			chk := h.eng().PrecheckAddNode(c.Request.Context(), cl.ID, srcluster.AddNodeCheckInput{
				Node: nodeWithGlobalPaths(h.Store, cl, n), HostInstanceID: n.HostInstanceID, AssignedTo: req.AssignedTo, SkipAgentCalls: true,
			})
			blocking := []string{"agent_match", "duplicate", "role_rule"}
			if n.HostInstanceID != "" {
				blocking = append(blocking, "host_instance")
			}
			if bad := chk.Failed(blocking...); bad != nil {
				c.JSON(http.StatusBadRequest, gin.H{"message": bad.Message, "data": chk})
				return
			}
			if n.Component == "fe" {
				if _, x := h.eng().PrecheckFE(c.Request.Context(), cl, n, action); x != nil {
					c.JSON(400, gin.H{"message": x.Error()})
					return
				}
			}
			added = nodeWithGlobalPaths(h.Store, cl, n)
			tp.Node = n
			tp.SoftwareBase = softBase
		}
		if added != nil && added.Component == "fe" && !h.eng().Cfg.DryRun {
			d, _, _, x := h.eng().FEJDKPlan(c.Request.Context(), cl, added)
			if x != nil {
				c.JSON(400, gin.H{"message": x.Error()})
				return
			}
			tp.JDKPlan = d.Message + "。执行时复检，必要时会切换目标主机系统默认 java 和 javac，可能影响同机服务。"
		}
	case "upgrade":
		rid, _ := body["release_id"].(string)
		rid = strings.TrimSpace(rid)
		if rid == "" {
			c.JSON(http.StatusBadRequest, gin.H{"message": "release_id 必填"})
			return
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), 90*time.Second)
		defer cancel()
		pre := h.eng().PrecheckUpgrade(ctx, cl.ID, rid)
		if pre == nil || !pre.OK {
			msg := "升级预检未通过"
			if pre != nil && strings.TrimSpace(pre.Summary) != "" {
				msg = pre.Summary
			}
			c.JSON(http.StatusBadRequest, gin.H{"message": msg, "data": pre})
			return
		}
		tp.ReleaseID = rid
		preJSON, _ := json.Marshal(pre)
		// NeedRollback 存预检结果（与 HA 类似）
		assigned, aerr := resolveTenantAssignee(h.Store, middleware.TenantID(c), req.AssignedTo)
		if aerr != nil {
			c.JSON(http.StatusBadRequest, gin.H{"message": aerr.Error()})
			return
		}
		desc := strings.TrimSpace(req.Description)
		if desc == "" {
			desc = fmt.Sprintf("SR %s · %s", srClusterActionLabel(action), cl.Name)
		}
		payloadBytes, _ := json.Marshal(tp)
		issue := &store.Issue{
			ID:           uuid.NewString(),
			TicketNo:     "S" + strings.ReplaceAll(uuid.NewString(), "-", "")[:10],
			IssueType:    store.IssueTypeSrCluster,
			InstanceID:   "",
			DBName:       cl.ID,
			SQLContent:   string(payloadBytes),
			Description:  desc,
			Submitter:    middleware.Username(c),
			AssignedTo:   assigned,
			NeedRollback: string(preJSON),
		}
		stampTenantID(c, func(tid string) {
			if issue != nil {
				issue.TenantID = tid
			}
		})
		unlock, ok, lockErr := h.Store.TryAdvisoryLock(c.Request.Context(), "sr-fe:"+cl.ID)
		if lockErr != nil || !ok {
			c.JSON(409, gin.H{"message": "集群正在变更，请稍后提交"})
			return
		}
		defer unlock()
		if live, x := h.Store.GetSrCluster(cl.ID); x != nil || live == nil {
			c.JSON(409, gin.H{"message": "登记已变化，请刷新"})
			return
		}
		if err := h.Store.CreateIssue(issue); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
			return
		}
		NotifyIssueCreatedAsync(h.Store, h.Secret, issue)
		c.JSON(http.StatusOK, gin.H{"data": gin.H{"issue": issue, "precheck": pre}})
		return
	case "remove_node", store.SrMaintenanceEnter:
		nodeID, _ := body["node_id"].(string)
		nodeID = strings.TrimSpace(nodeID)
		if nodeID == "" {
			c.JSON(http.StatusBadRequest, gin.H{"message": "node_id 必填"})
			return
		}
		n, err := h.Store.GetSrNode(nodeID)
		if err != nil || n == nil || n.ClusterID != cl.ID {
			c.JSON(http.StatusBadRequest, gin.H{"message": "节点不存在或不属于该集群"})
			return
		}
		if action == store.SrMaintenanceEnter {
			if n.Component != "fe" {
				c.JSON(400, gin.H{"message": "仅支持 FE 临时维护"})
				return
			}
			tp.Minutes, err = maintenanceInput(body, req.Description)
			if err != nil {
				c.JSON(400, gin.H{"message": err.Error()})
				return
			}
		}
		tp.Host = n.Host
		if n.Component == "fe" {
			p, x := h.eng().PrecheckFE(c.Request.Context(), cl, n, action)
			if x != nil {
				c.JSON(400, gin.H{"message": x.Error(), "data": p})
				return
			}
			tp.Role = p.Role
			tp.Check = &p
			if p.TwoVoter != nil {
				tp.Approval, err = twoVoterInput(body, req.Description, cl.Name, p.TwoVoter)
				if err != nil {
					c.JSON(400, gin.H{"message": err.Error()})
					return
				}
			} else if body["risk_confirmed"] == true {
				c.JSON(409, gin.H{"message": "拓扑发生变化，请重新预检"})
				return
			}
		}
		tp.NodeID = nodeID
		if n.Component == "fe" {
			break
		}
		if v, ok := body["force_drop"].(bool); ok {
			tp.ForceDrop = v
		} else if s, ok := body["force_drop"].(string); ok {
			tp.ForceDrop = s == "1" || strings.EqualFold(s, "true")
		}
	case "restore_node":
		nodeID, _ := body["node_id"].(string)
		nodeID = strings.TrimSpace(nodeID)
		if nodeID == "" {
			c.JSON(http.StatusBadRequest, gin.H{"message": "node_id 必填"})
			return
		}
		if err := h.eng().CheckRecommissionBE(c.Request.Context(), cl.ID, nodeID); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
			return
		}
		tp.NodeID = nodeID
	case "cluster_reinit":
		// no extra fields
	}

	var assigned string
	var aerr error
	if srScaling(action) {
		assigned, aerr = h.scalingAssignee(req.AssignedTo)
	} else {
		assigned, aerr = resolveTenantAssignee(h.Store, middleware.TenantID(c), req.AssignedTo)
	}
	if aerr != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": aerr.Error()})
		return
	}
	desc := strings.TrimSpace(req.Description)
	if desc == "" {
		desc = fmt.Sprintf("SR %s · %s", srClusterActionLabel(action), cl.Name)
	}
	payloadBytes, _ := json.Marshal(tp)
	issue := &store.Issue{
		ID:          uuid.NewString(),
		TicketNo:    "S" + strings.ReplaceAll(uuid.NewString(), "-", "")[:10],
		IssueType:   store.IssueTypeSrCluster,
		InstanceID:  "",
		DBName:      cl.ID,
		SQLContent:  string(payloadBytes),
		Description: desc,
		Submitter:   middleware.Username(c),
		AssignedTo:  assigned,
	}
	stampTenantID(c, func(tid string) {
		if issue != nil {
			issue.TenantID = tid
		}
	})
	if srScaling(action) {
		issue.TenantID = cl.TenantID
	}
	if err := h.Store.CreateIssue(issue); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	NotifyIssueCreatedAsync(h.Store, h.Secret, issue)
	c.JSON(http.StatusOK, gin.H{"data": gin.H{"issue": issue}})
}

func (h *SrClusterHandler) srTicketApprover(assignedTo string) string {
	if v := strings.TrimSpace(assignedTo); v != "" {
		return v
	}
	v, _ := h.Store.GetGlobalArg("sync_default_approver")
	return strings.TrimSpace(v)
}

func parseSrAddNodePayload(cl *store.SrCluster, body map[string]any) (*store.SrNode, string, error) {
	comp, _ := body["component"].(string)
	comp = strings.ToLower(strings.TrimSpace(comp))
	if comp != "fe" && comp != "be" {
		return nil, "", fmt.Errorf("component 须为 fe 或 be")
	}
	host, _ := body["host"].(string)
	host = strings.TrimSpace(host)
	if host == "" {
		return nil, "", fmt.Errorf("host 必填")
	}
	agentID, _ := body["agent_id"].(string)
	agentID = strings.TrimSpace(agentID)
	if agentID == "" {
		return nil, "", fmt.Errorf("agent_id 必填")
	}
	softBase, _ := body["software_base"].(string)
	explicitBase := strings.TrimRight(strings.TrimSpace(softBase), "/")

	hostInstID, _ := body["host_instance_id"].(string)
	n := &store.SrNode{
		ClusterID:      cl.ID,
		Component:      comp,
		Host:           host,
		AgentID:        agentID,
		HostInstanceID: strings.TrimSpace(hostInstID),
	}
	if comp == "fe" {
		if v, ok := body["is_primary_fe"].(bool); ok {
			n.IsPrimaryFE = v
		}
		role, _ := body["fe_role"].(string)
		role = strings.ToLower(strings.TrimSpace(role))
		if role == "leader" {
			return nil, "", fmt.Errorf("不可指定部署为 leader")
		}
		if n.IsPrimaryFE {
			n.FeRole = "follower"
		} else if role == "" {
			n.FeRole = "follower"
		} else if role != "follower" && role != "observer" {
			return nil, "", fmt.Errorf("FE 子角色仅支持 follower / observer")
		} else {
			n.FeRole = role
		}
		n.HTTPPort = cl.FeHTTPPort
		n.EditPort = cl.FeEditPort
		n.SystemdUnit = "fe-" + strconv.Itoa(cl.FeQueryPort)
		if explicitBase != "" {
			n.SoftwarePath = explicitBase + "/fe"
		}
	} else {
		dataRoot, _ := body["data_root"].(string)
		dataRoot = strings.TrimRight(strings.TrimSpace(dataRoot), "/")
		n.DataRoot = dataRoot
		n.HeartbeatPort = cl.BeHeartbeatPort
		n.SystemdUnit = "be-" + strconv.Itoa(n.HeartbeatPort)
		if explicitBase != "" {
			n.SoftwarePath = explicitBase + "/be"
		}
	}
	return n, explicitBase, nil
}

// nodeWithGlobalPaths 预检时把未填写的目录补成全局（或集群已填）路径，不写回节点登记。
func nodeWithGlobalPaths(st *store.DB, cl *store.SrCluster, n *store.SrNode) *store.SrNode {
	if n == nil {
		return nil
	}
	cp := *n
	fe, be, data := store.ResolveSrPaths(st, cl)
	if strings.TrimSpace(cp.SoftwarePath) == "" {
		base := fe
		if cp.Component == "be" {
			base = be
		}
		cp.SoftwarePath = strings.TrimRight(base, "/") + "/" + cp.Component
	}
	if cp.Component == "be" && strings.TrimSpace(cp.DataRoot) == "" {
		cp.DataRoot = data
	}
	return &cp
}

// ExecuteSrClusterTicket 审批通过后由 TicketHandler 调用。
func (h *SrClusterHandler) ExecuteSrClusterTicket(ctx context.Context, it *store.Issue) (*ticketexec.Result, error) {
	started := time.Now().UTC().Format(time.RFC3339)
	res := &ticketexec.Result{StartedAt: started, Engine: "sr_cluster", Success: true}
	var tp SrClusterTicketPayload
	if err := json.Unmarshal([]byte(it.SQLContent), &tp); err != nil {
		res.Success = false
		res.Message = "工单 payload 无效: " + err.Error()
		return res, nil
	}
	who := it.Submitter
	if who == "" {
		who = "ticket"
	}
	eng := h.eng()
	ops := srChangeOps(h.Store, eng.RetryChange)
	label := srClusterActionLabel(tp.Action)
	if tp.Approval != nil {
		label = "高风险 FE 缩容 3 → 2（无故障容忍能力）"
	}
	changeID, err := resumeClusterChange(prevChangeID(it.ExecuteResult), ops)
	if err != nil {
		res.Success = false
		res.ChangeID = changeID
		res.Message = err.Error()
		return res, nil
	}
	if changeID != "" {
		h.waitTicketChange(ctx, it, res, changeID, label, ops)
		return res, nil
	}

	switch strings.ToLower(strings.TrimSpace(tp.Action)) {
	case "repair_jdk":
		cl, x := h.Store.GetSrClusterInTenant(tp.ClusterID, it.TenantID)
		if x != nil || cl == nil || tp.Node == nil || tp.Node.ID != tp.NodeID || tp.Host != tp.Node.Host || it.Status != store.StatusRunning || it.DBName != cl.ID || it.TenantID != cl.TenantID {
			res.Success = false
			res.Message = "JDK 修复工单或目标无效"
			return res, nil
		}
		msg, x := eng.RepairJDK(ctx, cl, tp.Node, strings.TrimSuffix(tp.JDKPlan, "。会切换目标主机系统 Java 和 javac，影响同机服务，不重启 FE。"))
		if x != nil {
			res.Success = false
			msg = x.Error()
		}
		res.Message = msg
		_ = h.Store.AppendTenantAudit(cl.TenantID, it.Submitter, "sr.jdk.repair", it.ID+" "+tp.Host+" "+msg)
		return res, nil
	case "add_node":
		nodeID := strings.TrimSpace(tp.NodeID)
		if nodeID == "" {
			if tp.Node == nil {
				res.Success = false
				res.Message = "缺少节点信息"
				return res, nil
			}
			n := *tp.Node
			n.ClusterID = tp.ClusterID
			if err := h.Store.CreateSrNode(&n); err != nil {
				res.Success = false
				res.Message = "登记节点失败: " + err.Error()
				return res, nil
			}
			nodeID = n.ID
		}
		changeID, err = eng.StartAddNode(tp.ClusterID, nodeID, who)
	case "cluster_reinit":
		changeID, err = eng.StartClusterReinit(tp.ClusterID, who)
	case "upgrade":
		if strings.TrimSpace(tp.ReleaseID) == "" {
			res.Success = false
			res.Message = "缺少 release_id"
			return res, nil
		}
		changeID, err = eng.StartUpgrade(tp.ClusterID, tp.ReleaseID, who)
	case store.SrMaintenanceEnter:
		n, x := h.Store.GetSrNode(tp.NodeID)
		if x != nil || n == nil || n.ClusterID != tp.ClusterID {
			err = fmt.Errorf("维护目标不存在")
			break
		}
		changeID, err = eng.StartMaintenance(n, who, srcluster.MaintenanceRequest{IssueID: it.ID, Reason: it.Description, Host: tp.Host, Role: tp.Role, Minutes: tp.Minutes})
	case "remove_node":
		if strings.TrimSpace(tp.NodeID) == "" {
			res.Success = false
			res.Message = "缺少 node_id"
			return res, nil
		}
		if tp.Approval != nil {
			changeID, err = eng.StartTwoVoterRemoval(tp.ClusterID, tp.NodeID, who, it.ID)
		} else {
			changeID, err = eng.StartApprovedRemoval(tp.ClusterID, tp.NodeID, who, tp.ForceDrop, tp.Host, tp.Role)
		}
	case "restore_node":
		if strings.TrimSpace(tp.NodeID) == "" {
			res.Success = false
			res.Message = "缺少 node_id"
			return res, nil
		}
		changeID, err = eng.StartRecommissionBE(tp.ClusterID, tp.NodeID, who)
	default:
		res.Success = false
		res.Message = "未知操作: " + tp.Action
		return res, nil
	}
	if err != nil {
		res.Success = false
		res.Message = err.Error()
		return res, nil
	}
	h.waitTicketChange(ctx, it, res, changeID, label, ops)
	return res, nil
}

// waitTicketChange 等变更结束再返回，工单状态与变更真实结果一致；执行中持续写入步骤进度。
func (h *SrClusterHandler) waitTicketChange(ctx context.Context, it *store.Issue, res *ticketexec.Result, changeID, label string, ops clusterChangeOps) {
	persistTicketProgress(h.Store, it.ID, res, changeID)
	waitClusterChange(ctx, res, changeID, label, ops, func(r *ticketexec.Result) {
		persistTicketProgress(h.Store, it.ID, r, changeID)
	})
}

func persistTicketProgress(st *store.DB, issueID string, res *ticketexec.Result, changeID string) {
	res.ChangeID = changeID
	if strings.TrimSpace(res.Summary) == "" {
		res.Summary = "集群变更执行中…"
	}
	_ = st.UpdateIssueExec(issueID, store.StatusRunning, ticketexec.ToJSON(res))
}

func twoVoterInput(body map[string]any, reason, name string, plan *srcluster.TwoVoterPlan) (*srcluster.TwoVoterApproval, error) {
	if strings.TrimSpace(reason) == "" || body["risk_confirmed"] != true || body["traffic_confirmed"] != true || body["confirmed_cluster"] != name {
		return nil, fmt.Errorf("3 → 2 为高风险永久缩容，请重新核对集群名称、流量和故障风险，并填写原因")
	}
	return &srcluster.TwoVoterApproval{Plan: *plan, RiskConfirmed: true, TrafficConfirmed: true, ClusterName: name}, nil
}
