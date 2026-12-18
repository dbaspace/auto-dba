package srcluster

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"auto-dba/internal/nodecheck"
	"auto-dba/internal/store"
)

type feStage int

const (
	feStandard feStage = iota
	feSubmit
	feApproved
	feVerifyRemoval
	feVerifyAddition
)

type FECheck struct {
	onlineBefore int
	leaderHost   string
	failedCheck  string
	Warnings     []string      `json:"warnings,omitempty"`
	Journal      string        `json:"journal,omitempty"`
	TwoVoter     *TwoVoterPlan `json:"two_voter,omitempty"`
	Role         string        `json:"role"`
	Voters       int           `json:"voters"`
	After        int           `json:"after"`
	Online       int           `json:"online_after"`
	Quorum       int           `json:"quorum"`
	Entry        bool          `json:"entry"`
}

func feRole(n *store.SrNode) string {
	if !n.IsPrimaryFE && strings.EqualFold(n.FeRole, "observer") {
		return "OBSERVER"
	}
	return "FOLLOWER"
}

func (e *Engine) ProductionFE(cl *store.SrCluster) bool {
	env := strings.TrimSpace(cl.Environment)
	if strings.Contains(env, "生产") || strings.Contains(strings.ToLower(env), "prod") || strings.EqualFold(env, "prd") {
		return true
	}
	if env == "" {
		return false
	}
	var prod bool
	err := e.Store.QueryRow(`SELECT EXISTS(SELECT 1 FROM tbl_environments WHERE (id=? OR lower(code)=lower(?) OR name=?) AND (lower(code) LIKE '%prod%' OR lower(code)='prd' OR lower(name) LIKE '%prod%' OR name LIKE '%生产%'))`, env, env, env).Scan(&prod)
	return err != nil || prod
}

func (e *Engine) feRows(ctx context.Context, cl *store.SrCluster) ([]procVersionRow, error) {
	nodes, err := e.Store.ListSrNodes(cl.ID)
	if err != nil {
		return nil, err
	}
	user, pass, err := e.feCredentials(cl, nodes, false)
	if err != nil {
		return nil, err
	}
	for _, host := range feLiveQueryHosts(cl, nodes) {
		c, cancel := context.WithTimeout(ctx, 5*time.Second)
		rows, x := queryProcRowsDSN(c, buildFEDSN(user, pass, host, feQueryPort(cl)), "/frontends", false)
		cancel()
		if x == nil && len(rows) > 0 {
			return rows, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	return nil, fmt.Errorf("无法读取实时 FE 拓扑，请检查 FE 连接及权限")
}

func feTarget(rows []procVersionRow, n *store.SrNode) (*procVersionRow, error) {
	var target *procVersionRow
	for i := range rows {
		r := &rows[i]
		if !strings.EqualFold(r.Host, n.Host) {
			continue
		}
		if target != nil || (r.EditPort != "" && n.EditPort > 0 && r.EditPort != strconv.Itoa(n.EditPort)) {
			return nil, fmt.Errorf("FE 地址或 EditLogPort 与登记不一致")
		}
		target = r
	}
	return target, nil
}

func evaluateFE(rows []procVersionRow, n *store.SrNode, action string) (p FECheck, err error) {
	return evaluateFEPolicy(rows, n, action, feStandard)
}

func evaluateFEPolicy(rows []procVersionRow, n *store.SrNode, action string, stage feStage) (p FECheck, err error) {
	candidate := (stage == feSubmit || stage == feApproved) && action == "remove_node" && feHealth(rows).Voters == 3
	t, err := feTarget(rows, n)
	if err != nil {
		return p, err
	}
	if action == "recovered" {
		t = nil
	} else if action == "add_node" {
		if t != nil {
			return p, fmt.Errorf("目标已在 FE 成员列表中")
		}
		p.Role = feRole(n)
	} else {
		if t == nil {
			return p, fmt.Errorf("实时拓扑中未找到目标 FE，请核对登记地址")
		}
		p.Role = t.Role
		if t.Role == "LEADER" && action != "restart" {
			return p, fmt.Errorf("目标是当前 Leader，请先完成 Leader 转移")
		}
		if action == store.SrMaintenanceEnter && !procTruthy(t.Alive) {
			return p, fmt.Errorf("目标 FE 未在线，无法进入维护")
		}
	}
	removal := candidate && p.Role == "FOLLOWER"
	adding := action == "add_node" && p.Role == "FOLLOWER"
	expansion := adding || stage == feVerifyAddition
	journalOptional := removal || stage == feVerifyRemoval || expansion
	seen := map[string]bool{}
	leaders := 0
	var journal int64
	var journalErr error
	for i := range rows {
		r := &rows[i]
		host := strings.ToLower(strings.TrimSpace(r.Host))
		if host == "" || seen[host] {
			return p, fmt.Errorf("实时 FE 成员地址为空或重复，无法确认投票成员")
		}
		seen[host] = true
		switch r.Role {
		case "OBSERVER":
			continue
		case "LEADER":
			leaders++
			p.leaderHost = r.Host
			if expansion && r.Join != "" && !procTruthy(r.Join) {
				p.failedCheck = "fe_leader"
				return p, fmt.Errorf("Leader %s 未确认加入集群", r.Host)
			}
			if !procTruthy(r.Alive) {
				p.failedCheck = "fe_leader"
				return p, fmt.Errorf("Leader %s 不在线", r.Host)
			}
			journal, journalErr = strconv.ParseInt(r.ReplayedJournalID, 10, 64)
			if !journalOptional && (journalErr != nil || journal < 0) {
				return p, fmt.Errorf("Leader 日志位置未知")
			}
		case "FOLLOWER":
		default:
			return p, fmt.Errorf("未知 FE 角色 %q", r.Role)
		}
		p.Voters++
		if r != t && procTruthy(r.Alive) && (!expansion || r.Join == "" || procTruthy(r.Join)) {
			p.Online++
		}
	}
	if leaders != 1 {
		p.failedCheck = "fe_leader"
		return p, fmt.Errorf("需要唯一在线 Leader，当前 %d 个", leaders)
	}
	// A prospective voter must never contribute to the current majority.
	p.onlineBefore = p.Online
	if expansion && p.Online < p.Voters/2+1 {
		p.failedCheck = "fe_quorum"
		return p, fmt.Errorf("当前投票 FE 在线且有效 %d/%d，多数派要求 %d", p.Online, p.Voters, p.Voters/2+1)
	}
	p.After = p.Voters
	if p.Role != "OBSERVER" {
		switch action {
		case "remove_node":
			p.After--
		case "add_node":
			p.After++
			p.Online++
		}
	}
	p.Quorum = p.After/2 + 1
	if removal {
		p.TwoVoter, p.Warnings = twoVoterPlan(rows, n)
		for _, r := range rows {
			if r.Role != "FOLLOWER" || strings.EqualFold(r.Host, n.Host) {
				continue
			}
			id, x := strconv.ParseInt(r.ReplayedJournalID, 10, 64)
			p.Journal = "日志位置未知，无法计算差值"
			if journalErr == nil && journal >= 0 && x == nil && id >= 0 {
				p.Journal = fmt.Sprintf("Leader %d，保留 Follower %s 为 %d，差值 %d", journal, r.Host, id, journal-id)
			}
		}
		if stage == feSubmit {
			return p, nil
		}
		if len(p.Warnings) > 0 {
			return p, fmt.Errorf("执行复检失败，%s", strings.Join(p.Warnings, "，"))
		}
	}
	if action == "remove_node" && p.Role != "OBSERVER" && p.Online < p.Voters/2+1 {
		return p, fmt.Errorf("剩余成员无法维持变更前的多数派")
	}
	if action == "remove_node" && p.Role == "FOLLOWER" && p.Voters == 2 {
		return p, fmt.Errorf("禁止将两个投票 FE 继续缩减至一个")
	}
	if !removal && (action == "remove_node" || action == "add_node") {
		if p.Role != "OBSERVER" && (p.After < 1 || p.After%2 == 0) {
			p.failedCheck = "fe_count"
			return p, fmt.Errorf("投票 FE 将由 %d 变为 %d，须保持奇数。临时停机请使用「临时维护」", p.Voters, p.After)
		}
	}
	if p.Online < p.Quorum {
		return p, fmt.Errorf("操作后在线投票 FE %d 个，少于多数派 %d 个", p.Online, p.Quorum)
	}
	if expansion {
		p.Journal = followerJournalSummary(rows, journal, journalErr)
		return p, nil
	}
	for i := range rows {
		r := &rows[i]
		if r == t || r.Role == "OBSERVER" {
			continue
		}
		id, x := strconv.ParseInt(r.ReplayedJournalID, 10, 64)
		if !procTruthy(r.Alive) || (!journalOptional && (x != nil || id < journal)) {
			return p, fmt.Errorf("投票 FE %s 离线或日志未追平，请稍后重试", r.Host)
		}
	}
	return p, nil
}

func (e *Engine) checkMaintenanceAgent(n *store.SrNode) error {
	ag, err := e.Store.GetSrAgent(n.AgentID)
	if err != nil || ag == nil {
		return fmt.Errorf("未找到绑定的 Agent")
	}
	if !nodecheck.AgentMatchesHost(ag.BaseURL, ag.HostInstID, n.HostInstanceID, n.Host) {
		return fmt.Errorf("Agent 与目标 FE 主机不匹配，请核对节点登记")
	}
	return nil
}

func (e *Engine) CheckFE(ctx context.Context, cl *store.SrCluster, n *store.SrNode, action string) (FECheck, error) {
	return e.checkFE(ctx, cl, n, action, feStandard)
}

func (e *Engine) checkFE(ctx context.Context, cl *store.SrCluster, n *store.SrNode, action string, stage feStage) (FECheck, error) {
	var p FECheck
	if n.Component != "fe" || n.ClusterID != cl.ID {
		return p, fmt.Errorf("目标不是该集群的 FE")
	}
	var conflict error
	if stage == feSubmit {
		conflict = e.rejectIfActiveFEChange(cl.ID)
	} else if m, err := e.Store.ActiveSrMaintenance(cl.ID); err != nil {
		return p, err
	} else if m != nil {
		return p, fmt.Errorf("%s 正在维护，请先结束维护", m.Host)
	}
	if conflict != nil && action != "remove_node" {
		return p, conflict
	}
	rows, err := e.feRows(ctx, cl)
	if err != nil {
		return p, err
	}
	copyNode := *n
	if copyNode.EditPort == 0 {
		copyNode.EditPort = cl.FeEditPort
	}
	p, err = evaluateFEPolicy(rows, &copyNode, action, stage)
	if err != nil {
		return p, err
	}
	preview := stage == feSubmit && p.TwoVoter != nil
	check := func(x error) error {
		if preview && x != nil {
			p.Warnings = append(p.Warnings, x.Error())
			return nil
		}
		return x
	}
	if err = check(conflict); err != nil {
		return p, err
	}
	if p.TwoVoter == nil && action == "remove_node" && p.Role != "OBSERVER" && p.After < 3 && e.ProductionFE(cl) {
		return p, fmt.Errorf("生产集群至少保留 3 个投票 FE")
	}
	if action == "remove_node" && (n.IsPrimaryFE || strings.EqualFold(n.Host, cl.FeHost)) {
		if err = check(fmt.Errorf("请先迁移首 FE 或平台连接入口")); err != nil {
			return p, err
		}
	}
	if p.TwoVoter != nil {
		// Membership removal must also work for an unreachable or uninstalled target.
		if n.AgentID != "" {
			if err = check(e.checkMaintenanceAgent(n)); err != nil {
				return p, err
			}
		}
		if n.SystemdUnit == "" || n.AgentID == "" {
			p.Warnings = append(p.Warnings, "目标主机服务状态需人工确认")
		}
		if t, _ := feTarget(rows, &copyNode); t != nil && !procTruthy(t.Alive) {
			p.Warnings = append(p.Warnings, "目标 Follower 离线，运行版本可缺失")
		}
		if strings.HasPrefix(p.TwoVoter.Version, "保留节点") {
			p.Warnings = append(p.Warnings, p.TwoVoter.Version)
		}
	} else if action == store.SrMaintenanceEnter || action == "remove_node" {
		if n.SystemdUnit == "" {
			if err = check(fmt.Errorf("FE 未配置 systemd_unit")); err != nil {
				return p, err
			}
		}
		if action == store.SrMaintenanceEnter || p.TwoVoter != nil {
			err = e.checkMaintenanceAgent(n)
		}
		if err == nil {
			if preview {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 2*time.Second)
				defer cancel()
			}
			err = e.stepAgentsHealth(ctx, []store.SrNode{*n}, &store.SrChangeStep{})
		}
		if err = check(err); err != nil {
			return p, err
		}
		p.Entry = strings.EqualFold(n.Host, cl.FeHost)
		if nodes, x := e.Store.ListSrNodes(cl.ID); x == nil {
			if link := e.LinkedInstance(cl, nodes); link != nil {
				for _, host := range splitHosts(link.Host) {
					if strings.EqualFold(credDomainKey(host), credDomainKey(n.Host)) {
						p.Entry = true
					}
				}
			}
		}
	}
	return p, nil
}

func (e *Engine) PrecheckFE(ctx context.Context, cl *store.SrCluster, n *store.SrNode, action string) (FECheck, error) {
	return e.checkFE(ctx, cl, n, action, feSubmit)
}
