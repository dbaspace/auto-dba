package srcluster

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"auto-dba/internal/notify"
	"auto-dba/internal/store"
)

func maintenanceType(t string) bool {
	return t == store.SrMaintenanceEnter || t == store.SrMaintenanceEnd
}

// All FE mutations, including retries and operations dispatched by different
// ticket workers, share a session lock. BE-only changes do not take it.
func (e *Engine) guardFE(ctx context.Context, ch *store.SrChange, nodes map[string]*store.SrNode) (func(), error) {
	protect := maintenanceType(ch.Type) || changeUpdatesClusterLifecycle(ch.Type) || ch.Type == store.SrChangeUpgrade || ch.Type == store.SrChangeUpgradeRollback || ch.Type == store.SrChangeRemoveFE || ch.Type == store.SrChangeAddFE
	for _, s := range ch.Steps {
		if n := nodes[s.NodeID]; n != nil && n.Component == "fe" && !strings.HasPrefix(s.StepKey, "put_conf_") {
			protect = true
		}
	}
	if !protect {
		return func() {}, nil
	}
	release, ok, err := e.Store.TryAdvisoryLock(ctx, "sr-fe:"+ch.ClusterID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("已有 FE 操作正在执行，请稍后重试")
	}
	m, err := e.Store.ActiveSrMaintenance(ch.ClusterID)
	if err == nil && m != nil && ch.Type != store.SrMaintenanceEnd {
		// Allow starting a different, failed FE to restore quorum.
		if ch.Type == store.SrChangeStartNode && len(ch.Steps) > 0 && ch.Steps[0].NodeID != m.NodeID {
			return release, nil
		}
		err = fmt.Errorf("%s 正在维护，请先结束维护", m.Host)
	}
	if err != nil {
		release()
		return nil, err
	}
	return release, nil
}

type MaintenanceRequest struct {
	ID, IssueID, Reason, Host, Role string
	Minutes                         int
}

func (e *Engine) StartMaintenance(n *store.SrNode, who string, r MaintenanceRequest) (string, error) {
	typ, title := store.SrMaintenanceEnter, "复核多数派、停止 FE 并验证剩余成员"
	if n == nil || n.Component != "fe" || n.Host != r.Host {
		return "", fmt.Errorf("维护目标已变化")
	}
	if r.ID != "" {
		typ, title = store.SrMaintenanceEnd, "启动 FE 并等待日志追平"
	} else if r.IssueID == "" || r.Minutes < 1 || r.Minutes > 1440 || strings.TrimSpace(r.Reason) == "" {
		return "", fmt.Errorf("维护工单、原因或时长无效")
	}
	b, err := json.Marshal(r)
	if err != nil {
		return "", err
	}
	ch := &store.SrChange{ClusterID: n.ClusterID, Type: typ, CreatedBy: who, PayloadJSON: string(b)}
	if err = e.Store.CreateSrChange(ch); err != nil {
		return "", err
	}
	if err = e.Store.CreateSrChangeStep(&store.SrChangeStep{ChangeID: ch.ID, NodeID: n.ID, Seq: 1, StepKey: typ, Title: title}); err != nil {
		_ = e.Store.UpdateSrChangeStatus(ch.ID, store.SrChangeFailed, err.Error())
		return "", err
	}
	go e.runChange(ch.ID)
	return ch.ID, nil
}

func (e *Engine) runMaintenance(ctx context.Context, ch *store.SrChange, cl *store.SrCluster, n *store.SrNode, s *store.SrChangeStep) (err error) {
	var r MaintenanceRequest
	if json.Unmarshal([]byte(ch.PayloadJSON), &r) != nil || n == nil || n.Host != r.Host || n.Component != "fe" || n.SystemdUnit == "" {
		return fmt.Errorf("维护目标或服务配置已变化")
	}
	if e.Cfg.DryRun {
		s.LogText = "dry-run: " + ch.Type
		return nil
	}
	enter := ch.Type == store.SrMaintenanceEnter
	now := time.Now().Unix()
	m := &store.SrMaintenance{ID: ch.ID, ClusterID: cl.ID, NodeID: n.ID, Host: n.Host, IssueID: r.IssueID, Operator: ch.CreatedBy, Reason: r.Reason, StartedAt: now, ExpectedEndAt: now + int64(r.Minutes)*60}
	if enter {
		p, x := e.CheckFE(ctx, cl, n, ch.Type)
		if x != nil {
			return x
		}
		if p.Role != r.Role {
			return fmt.Errorf("目标角色已变化，请重新申请")
		}
		if err = e.Store.BeginSrMaintenance(*m); err != nil {
			return fmt.Errorf("维护工单已执行或存在其他维护: %w", err)
		}
	} else {
		m, err = e.Store.ActiveSrMaintenance(cl.ID)
		if err != nil {
			return err
		}
		if m == nil || m.ID != r.ID || m.NodeID != n.ID || m.Host != n.Host {
			return fmt.Errorf("维护记录已变化，请刷新")
		}
		if err = e.Store.SetSrMaintenance(m.ID, "recovering", "", ch.CreatedBy); err != nil {
			return err
		}
	}
	defer func() {
		if err != nil {
			state := "recovery_failed"
			if enter {
				state = "enter_failed"
			}
			if x := e.Store.SetSrMaintenance(m.ID, state, err.Error(), ch.CreatedBy); x != nil {
				err = fmt.Errorf("%v，保存异常状态失败: %w", err, x)
			}
			go notify.SrMaintenance(e.Store, e.Secret, *m, "执行异常，请核对现场")
		}
	}()
	if enter {
		auth, x := e.agentAuth(n.AgentID)
		if x != nil {
			return x
		}
		if _, err = e.Agent.SystemdCtrl(ctx, auth, SystemdCtrlReq{Action: "stop", Unit: n.SystemdUnit, ChangeID: s.ChangeID, StepID: s.ID}); err != nil {
			return err
		}
		n.Status = store.SrNodeStopped
	} else {
		if err = e.checkMaintenanceAgent(n); err != nil {
			return err
		}
		rows, x := e.feRows(ctx, cl)
		if x != nil {
			return x
		}
		t, x := feTarget(rows, n)
		if x != nil {
			return x
		}
		if t == nil {
			return fmt.Errorf("目标已不在成员列表中，禁止直接启动")
		}
		if !procTruthy(t.Alive) || !e.systemdUnitActive(ctx, n) {
			auth, x := e.agentAuth(n.AgentID)
			if x != nil {
				return x
			}
			if _, err = e.startUnitWithDiag(ctx, auth, cl, n, n.SystemdUnit, "start", s); err != nil {
				return err
			}
		}
	}
	if err = e.waitFE(ctx, cl, n, enter); err != nil {
		return err
	}
	status, who, event := "active", "", "维护开始"
	if !enter {
		n.Status = store.SrNodeReady
		status, who, event = "ended", ch.CreatedBy, "维护结束，请确认业务流量已恢复"
	}
	if err = e.Store.SetSrPowerStatus(n.ID, n.Status); err != nil {
		return err
	}
	if err = e.Store.SetSrMaintenance(m.ID, status, "", who); err != nil {
		return err
	}
	s.LogText = n.Host + " " + event + "，已验证实时 FE 成员与日志位置"
	go notify.SrMaintenance(e.Store, e.Secret, *m, event)
	return nil
}

func (e *Engine) waitFE(ctx context.Context, cl *store.SrCluster, n *store.SrNode, stopped bool) error {
	return e.waitForFEState(ctx, cl, func(rows []procVersionRow) error {
		return verifyMaintenance(rows, n, stopped)
	})
}

func (e *Engine) waitForFEState(ctx context.Context, cl *store.SrCluster, verify func([]procVersionRow) error) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	for {
		rows, err := e.feRows(ctx, cl)
		if err == nil {
			err = verify(rows)
		}
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("FE 状态验证未完成: %w", err)
		case <-time.After(3 * time.Second):
		}
	}
}
func verifyMaintenance(rows []procVersionRow, n *store.SrNode, stopped bool) error {
	t, err := feTarget(rows, n)
	if err != nil {
		return err
	}
	if t == nil {
		return fmt.Errorf("目标 FE 不在成员列表中")
	}
	if stopped {
		if t.Alive != "false" && t.Alive != "0" {
			return fmt.Errorf("等待 FE 离线")
		}
		_, err = evaluateFE(rows, n, "verify")
		return err
	}
	if !procTruthy(t.Alive) {
		return fmt.Errorf("等待 FE 上线")
	}
	// Verify all voters, including the recovered target.
	if _, err = evaluateFE(rows, n, "recovered"); err != nil {
		return err
	}
	if t.Role == "OBSERVER" {
		for _, r := range rows {
			if r.Role == "LEADER" && r.ReplayedJournalID != t.ReplayedJournalID {
				return fmt.Errorf("等待 Observer 日志追平")
			}
		}
	}
	return nil
}

func (e *Engine) runCheckedStep(ctx context.Context, ch *store.SrChange, cl *store.SrCluster, byID map[string]*store.SrNode, nodes []store.SrNode, s *store.SrChangeStep) error {
	n := byID[s.NodeID]
	if maintenanceType(ch.Type) {
		return e.runMaintenance(ctx, ch, cl, n, s)
	}
	if ch.Type == store.SrChangeRemoveFE && len(ch.Steps) != 4 {
		return fmt.Errorf("下线步骤不完整，请重新申请")
	}
	if isTwoVoterChange(ch) {
		return e.runTwoVoterStep(ctx, ch, cl, n, s)
	}
	if ch.Type == store.SrChangeAddFE && !e.Cfg.DryRun {
		if n == nil || n.Component != "fe" {
			return fmt.Errorf("扩容目标 FE 缺失")
		}
		if strings.HasPrefix(s.StepKey, "prepare_fe_") {
			if _, err := e.CheckFE(ctx, cl, n, "add_node"); err != nil {
				return err
			}
		}
		nodes = []store.SrNode{*n}
		if feRole(n) == "FOLLOWER" {
			if s.StepKey == "verify_frontends" {
				return e.waitAddedFollower(ctx, cl, n, s)
			}
		}
	}
	// Pending changes created before managed FE units have no preparation step.
	if n != nil && (s.StepKey == "bootstrap_fe_primary" || strings.HasPrefix(s.StepKey, "start_follower_")) {
		prepared := false
		for _, st := range ch.Steps {
			if st.StepKey == "prepare_fe_"+n.ID {
				prepared = true
				break
			}
		}
		if !prepared {
			if err := e.stepPrepareFE(ctx, cl, n, s); err != nil {
				return err
			}
		}
	}
	if n != nil && n.Component == "fe" && !e.Cfg.DryRun {
		switch {
		case ch.Type == store.SrChangeStartNode && strings.HasPrefix(s.StepKey, "start_node_") && !n.IsPrimaryFE:
			rows, x := e.feRows(ctx, cl)
			if x == nil {
				t, x := feTarget(rows, n)
				if x != nil {
					return x
				}
				if t == nil {
					return fmt.Errorf("目标已脱离集群，请先核对成员")
				}
				if t.Join != "" && !procTruthy(t.Join) {
					return e.startManagedFE(ctx, cl, n, s, false)
				}
			} else if n.Status == store.SrNodePending || n.Status == "joining" || n.Status == store.SrNodeFailed {
				return x
			}
		case strings.HasPrefix(s.StepKey, "restart_node_") || ch.Type == store.SrChangeStopNode && strings.HasPrefix(s.StepKey, "stop_node_"):
			prod := e.ProductionFE(cl)
			if ch.Type == store.SrChangeStopNode && prod {
				return fmt.Errorf("生产 FE 停机请提交临时维护工单")
			}
			if prod {
				if _, err := e.CheckFE(ctx, cl, n, "restart"); err != nil {
					return err
				}
				if err := e.execStep(ctx, cl, byID, nodes, s); err != nil {
					return err
				}
				return e.waitFE(ctx, cl, n, false)
			}
		case ch.Type == store.SrChangeAddFE && strings.HasPrefix(s.StepKey, "add_follower_"):
			if _, err := e.CheckFE(ctx, cl, n, "add_node"); err != nil {
				return err
			}
		case ch.Type == store.SrChangeRemoveFE && strings.HasPrefix(s.StepKey, "drop_follower_"):
			p, err := e.CheckFE(ctx, cl, n, "remove_node")
			if err != nil {
				return err
			}
			if s.Title != "DROP "+p.Role {
				return fmt.Errorf("下线角色已变化，请重新申请")
			}
			target := *n
			target.FeRole = p.Role
			return e.stepDropFollower(ctx, cl, &target, s)
		case ch.Type == store.SrChangeRemoveFE && (s.StepKey == "verify_frontends" || strings.HasPrefix(s.StepKey, "stop_node_")):
			rows, err := e.feRows(ctx, cl)
			if err != nil {
				return err
			}
			t, err := feTarget(rows, n)
			if err != nil {
				return err
			}
			if t != nil {
				return fmt.Errorf("目标仍在 FE 成员列表中，暂停后续步骤")
			}
		case ch.Type == store.SrChangeAddFE && s.StepKey == "verify_frontends":
			if err := e.waitFE(ctx, cl, n, false); err != nil {
				return err
			}
		}
	}
	return e.execStep(ctx, cl, byID, nodes, s)
}
