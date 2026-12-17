package srcluster

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"auto-dba/internal/notify"
	"auto-dba/internal/store"
)

// TwoVoterPlan is calculated from SHOW PROC, never from the request body.
// Bind approval to the exact voters, target service and validation record.
type TwoVoterPlan struct {
	Version   string    `json:"version"`
	Evidence  string    `json:"evidence"`
	Remaining [2]string `json:"remaining"`
	Target    string    `json:"target"`
	AgentID   string    `json:"agent_id"`
	Unit      string    `json:"unit"`
}

type TwoVoterApproval struct {
	Plan             TwoVoterPlan `json:"plan"`
	RiskConfirmed    bool         `json:"risk_confirmed"`
	TrafficConfirmed bool         `json:"traffic_confirmed"`
	ClusterName      string       `json:"confirmed_cluster"`
}

func voterAddress(r procVersionRow) string { return strings.ToLower(r.Host) + ":" + r.EditPort }

func twoVoterPlan(rows []procVersionRow, n *store.SrNode) (*TwoVoterPlan, []string) {
	var warnings []string
	versions := map[string]bool{}
	plan := &TwoVoterPlan{AgentID: n.AgentID, Unit: n.SystemdUnit}
	var keep []string
	for _, r := range rows {
		if r.Role == "OBSERVER" {
			continue
		}
		if !procTruthy(r.Alive) {
			warnings = append(warnings, "投票 FE "+r.Host+" 未在线")
		}
		if r.EditPort == "" {
			warnings = append(warnings, "投票 FE "+r.Host+" 缺少 EditLogPort")
		}
		versions[r.Version] = true
		if strings.EqualFold(r.Host, n.Host) {
			if r.Role != "FOLLOWER" || r.EditPort != fmt.Sprint(n.EditPort) {
				warnings = append(warnings, "目标角色或日志端口不匹配")
			}
			plan.Target = voterAddress(r)
		} else {
			keep = append(keep, voterAddress(r))
		}
	}
	if plan.Target == "" || len(keep) != 2 {
		warnings = append(warnings, "仅支持三个投票 FE 下线一个 Follower")
	}
	sort.Strings(keep)
	copy(plan.Remaining[:], keep)
	if len(versions) != 1 || versions[""] || versions["-"] {
		warnings = append(warnings, "三个投票 FE 的实际 Version 须明确且一致")
	} else {
		for version := range versions {
			plan.Version = version
		}
	}
	return plan, warnings
}

// Read without the global-argument cache so revocations apply at the DROP step.
func (e *Engine) validateTwoVoterVersion(ctx context.Context, cl *store.SrCluster, plan *TwoVoterPlan) error {
	var raw string
	err := e.Store.QueryRowContext(ctx, "SELECT value FROM tbl_global_args WHERE key=?", "sr_two_voter_validations").Scan(&raw)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	var records map[string]struct {
		Version  string `json:"version"`
		Evidence string `json:"evidence"`
	}
	if raw != "" && json.Unmarshal([]byte(raw), &records) != nil {
		return fmt.Errorf("sr_two_voter_validations 配置格式错误")
	}
	record := records[cl.ID]
	if plan.Version == "" || record.Version != plan.Version || strings.TrimSpace(record.Evidence) == "" {
		return fmt.Errorf("集群 %s 尚无匹配版本 %q 的 3 → 2 → 3 验证记录，执行前须补齐", cl.Name, plan.Version)
	}
	plan.Evidence = record.Evidence
	return nil
}

func (e *Engine) approvedTwoVoter(ctx context.Context, cl *store.SrCluster, n *store.SrNode, issueID string) (*TwoVoterPlan, error) {
	it, err := e.Store.GetIssue(issueID)
	if err != nil {
		return nil, err
	}
	if it == nil || it.Status != store.StatusRunning || it.IssueType != store.IssueTypeSrCluster || it.TenantID != cl.TenantID || it.DBName != cl.ID || strings.TrimSpace(it.AssignedTo) == "" || strings.TrimSpace(it.Description) == "" {
		return nil, fmt.Errorf("3 → 2 只能由审批通过且正在执行的专项工单发起")
	}
	var tp struct {
		ClusterID string            `json:"cluster_id"`
		NodeID    string            `json:"node_id"`
		Action    string            `json:"action"`
		Role      string            `json:"role"`
		Host      string            `json:"host"`
		Approval  *TwoVoterApproval `json:"two_voter_approval"`
	}
	if json.Unmarshal([]byte(it.SQLContent), &tp) != nil || tp.Action != "remove_node" || tp.ClusterID != cl.ID || tp.NodeID != n.ID || tp.Host != n.Host || tp.Role != "FOLLOWER" || tp.Approval == nil {
		return nil, fmt.Errorf("专项工单与当前节点不匹配")
	}
	a := tp.Approval
	if !a.RiskConfirmed || !a.TrafficConfirmed || a.ClusterName != cl.Name {
		return nil, fmt.Errorf("缺少双 FE 风险、流量或集群名称确认")
	}
	var busy bool
	if err := e.Store.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tbl_sr_changes WHERE cluster_id=? AND id<>? AND status IN ('pending','running'))`, cl.ID, issueID).Scan(&busy); err != nil {
		return nil, err
	}
	if busy {
		return nil, fmt.Errorf("集群有其他进行中的变更，禁止专项缩容")
	}
	p, err := e.checkFE(ctx, cl, n, "remove_node", feApproved)
	if err != nil {
		return nil, err
	}
	// A missing record can be supplied before execution. Never ignore a
	// change to an existing approval binding or skip live validation.
	if p.TwoVoter != nil {
		if a.Plan.Version == "" {
			a.Plan.Version = p.TwoVoter.Version
		}
		if a.Plan.Evidence == "" {
			a.Plan.Evidence = p.TwoVoter.Evidence
		}
	}
	if p.TwoVoter == nil || *p.TwoVoter != a.Plan {
		return nil, fmt.Errorf("审批后成员、版本、Agent 或验证记录已变化，请重新申请")
	}
	return p.TwoVoter, nil
}

func verifyTwoVoters(rows []procVersionRow, n *store.SrNode, plan TwoVoterPlan) error {
	if _, err := evaluateFEPolicy(rows, n, "recovered", feVerifyRemoval); err != nil {
		return err
	}
	var keep []string
	for _, r := range rows {
		if strings.EqualFold(r.Host, n.Host) {
			return fmt.Errorf("目标 FE 仍在成员列表中")
		}
		if r.Role == "OBSERVER" {
			continue
		}
		if r.Version != plan.Version {
			return fmt.Errorf("剩余 FE 版本变化")
		}
		keep = append(keep, voterAddress(r))
	}
	sort.Strings(keep)
	if len(keep) != 2 || keep[0] != plan.Remaining[0] || keep[1] != plan.Remaining[1] {
		return fmt.Errorf("剩余投票成员与审批计划不一致")
	}
	return nil
}

type FEHealth struct {
	Voters int `json:"voters"`
	Online int `json:"online"`
	Quorum int `json:"quorum"`
}

func feHealth(rows []procVersionRow) FEHealth {
	var h FEHealth
	for _, r := range rows {
		if r.Role == "FOLLOWER" || r.Role == "LEADER" {
			h.Voters++
			if procTruthy(r.Alive) {
				h.Online++
			}
		}
	}
	h.Quorum = h.Voters/2 + 1
	return h
}

func (e *Engine) checkUpgradeVoters(ctx context.Context, cl *store.SrCluster) error {
	if e.Cfg.DryRun {
		return nil
	}
	rows, err := e.feRows(ctx, cl)
	if err != nil {
		return err
	}
	if feHealth(rows).Voters == 2 {
		return fmt.Errorf("双投票 FE 无法容忍停机，请先扩容至三个健康投票 FE 再升级")
	}
	return nil
}

func isTwoVoterChange(ch *store.SrChange) bool {
	return ch.Type == store.SrChangeRemoveFE && ch.PayloadJSON != ""
}

// Validate the full sequence before DROP, including on retries.
func validTwoVoterSteps(steps []store.SrChangeStep) bool {
	if len(steps) != 4 || steps[0].NodeID == "" {
		return false
	}
	id := steps[0].NodeID
	for i, key := range []string{"drop_follower_" + id, "stop_node_" + id, "verify_frontends", "finalize"} {
		if steps[i].NodeID != id || steps[i].StepKey != key {
			return false
		}
	}
	return true
}

// Run under the cluster advisory lock. A resumed stop must never act on a
// replacement host, or on a member that has rejoined since DROP.
func (e *Engine) runTwoVoterStep(ctx context.Context, ch *store.SrChange, cl *store.SrCluster, n *store.SrNode, s *store.SrChangeStep) error {
	var plan TwoVoterPlan
	if n == nil || n.Component != "fe" || e.Cfg.DryRun || json.Unmarshal([]byte(ch.PayloadJSON), &plan) != nil {
		return fmt.Errorf("专项下线目标或记录无效")
	}
	port := n.EditPort
	if port == 0 {
		port = cl.FeEditPort
	}
	if plan.Target != fmt.Sprintf("%s:%d", strings.ToLower(n.Host), port) || plan.AgentID != n.AgentID || plan.Unit != n.SystemdUnit {
		return fmt.Errorf("目标 FE 或 Agent 已变化，停止执行")
	}
	if s.StepKey == "drop_follower_"+n.ID {
		current, err := e.approvedTwoVoter(ctx, cl, n, ch.ID)
		if err != nil {
			return err
		}
		if plan != *current {
			return fmt.Errorf("专项审批记录已变化")
		}
		target := *n
		target.FeRole = "follower"
		if err = e.stepDropFollower(ctx, cl, &target, s); err != nil {
			// The server may have committed DROP even if the reply was lost.
			rows, x := e.feRows(ctx, cl)
			if x != nil || verifyTwoVoters(rows, n, plan) != nil {
				return fmt.Errorf("DROP FOLLOWER 返回异常，未能确认移除结果，未停服务，请核对成员: %w", err)
			}
		}
		s.LogText = "已执行 DROP FOLLOWER " + plan.Target + "，投票 FE 3 → 2"
		notify.SrTwoVoters(e.Store, e.Secret, ch.ID, cl.Name)
		return nil
	}
	rows, err := e.feRows(ctx, cl)
	if err != nil {
		return err
	}
	if err = verifyTwoVoters(rows, n, plan); err != nil {
		return err
	}
	switch s.StepKey {
	case "stop_node_" + n.ID:
		if err = e.checkMaintenanceAgent(n); err != nil {
			return err
		}
		return e.stepStopNode(ctx, n, s)
	case "verify_frontends", "finalize":
		s.LogText = "剩余投票 FE 2/2 在线，多数派 2，容错数 0"
		return nil
	default:
		return fmt.Errorf("未知专项下线步骤")
	}
}

// Check before any file writes or BE upgrade steps, also on retry.
func (e *Engine) guardDisruptiveFE(ctx context.Context, cl *store.SrCluster, ch *store.SrChange, nodes map[string]*store.SrNode) error {
	if e.Cfg.DryRun {
		return nil
	}
	if ch.Type == store.SrChangeUpgrade {
		return e.checkUpgradeVoters(ctx, cl)
	}
	for _, s := range ch.Steps {
		if s.Status == store.SrStepSuccess || s.Status == store.SrStepSkipped {
			continue
		}
		n := nodes[s.NodeID]
		if n == nil || n.Component != "fe" {
			continue
		}
		if strings.HasPrefix(s.StepKey, "restart_node_") || strings.HasPrefix(s.StepKey, "rollback_node_") || ch.Type == store.SrChangeStopNode {
			rows, err := e.feRows(ctx, cl)
			if err != nil {
				return err
			}
			if feHealth(rows).Voters != 2 {
				return nil
			}
			target, err := feTarget(rows, n)
			if err != nil {
				return err
			}
			if target == nil || target.Role != "OBSERVER" {
				return fmt.Errorf("双投票 FE 禁止停机或重启投票成员，请先扩容至三个健康投票 FE")
			}
		}
	}
	return nil
}
