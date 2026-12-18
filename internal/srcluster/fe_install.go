package srcluster

import (
	"context"
	"fmt"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"auto-dba/internal/store"
)

func feUnit(cl *store.SrCluster, n *store.SrNode) string {
	if n.SystemdUnit != "" {
		return strings.TrimSuffix(n.SystemdUnit, ".service")
	}
	return fmt.Sprintf("fe-%d", cl.FeQueryPort)
}

func (e *Engine) feService(ctx context.Context, cl *store.SrCluster, n *store.SrNode, action, helper, owner string) (string, error) {
	if e.Cfg.DryRun {
		return "dry-run", nil
	}
	auth, err := e.agentAuth(n.AgentID)
	if err != nil {
		return "", err
	}
	var resp JobResp
	code, err := e.Agent.doJSON(ctx, "POST", auth, "/v1/sr/fe/service", map[string]string{
		"unit": feUnit(cl, n), "home": nodeSoftwarePath(e.Store, cl, n), "action": action, "helper": helper, "owner": owner,
	}, &resp)
	if code == 404 {
		return "", fmt.Errorf("请先更新目标主机 %s 的 Node Agent，当前版本不支持前台 FE 服务", n.Host)
	}
	if err != nil {
		return "", err
	}
	if !resp.OK {
		return "", fmt.Errorf("FE 服务操作 %s 未确认成功：%s", action, resp.Message)
	}
	return resp.Message, nil
}

func (e *Engine) RepairFEUnit(ctx context.Context, cl *store.SrCluster, n *store.SrNode) (string, error) {
	if n == nil || n.ClusterID != cl.ID || n.Component != "fe" || n.SystemdUnit == "" {
		return "", fmt.Errorf("未登记目标 FE 服务")
	}
	unlock, ok, err := e.Store.TryAdvisoryLock(ctx, "sr-fe:"+cl.ID)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("FE 变更执行中")
	}
	defer unlock()
	if err = e.rejectIfActiveFEChange(cl.ID); err != nil {
		return "", err
	}
	if err = e.checkMaintenanceAgent(n); err != nil {
		return "", err
	}
	if err = e.verifyHome(ctx, cl, n); err != nil {
		return "", err
	}
	return e.feService(ctx, cl, n, "repair", "", "repair")
}

// FEJDKPlan is read-only, including when the caller is creating an approval.
func (e *Engine) FEJDKPlan(ctx context.Context, cl *store.SrCluster, n *store.SrNode) (jdkDecision, int, int, error) {
	if err := e.checkMaintenanceAgent(n); err != nil {
		return jdkDecision{}, 0, 0, err
	}
	if _, err := e.feService(ctx, cl, n, "check", "", "check"); err != nil {
		return jdkDecision{}, 0, 0, err
	}
	if cl.ReleaseID == "" {
		rel, x := e.Store.GetSrReleaseByVersion(cl.Version)
		if x != nil || rel == nil {
			return jdkDecision{}, 0, 0, fmt.Errorf("无法读取集群绑定的版本目录")
		}
	}
	return e.javaPlan(ctx, cl, n)
}
func (e *Engine) javaPlan(ctx context.Context, cl *store.SrCluster, n *store.SrNode) (jdkDecision, int, int, error) {
	rel, err := e.Store.GetSrRelease(cl.ReleaseID)
	if err != nil {
		return jdkDecision{}, 0, 0, err
	}
	if rel == nil && cl.Version != "" {
		rel, err = e.Store.GetSrReleaseByVersion(cl.Version)
		if err != nil {
			return jdkDecision{}, 0, 0, err
		}
	}
	if rel == nil {
		if cl.ReleaseID != "" || cl.Version == "" {
			return jdkDecision{}, 0, 0, fmt.Errorf("无法读取集群绑定的版本目录")
		}
		rel = &store.SrRelease{Version: cl.Version}
	}
	min, max := releaseJDKRange(rel)
	auth, err := e.agentAuth(n.AgentID)
	if err != nil {
		return jdkDecision{}, 0, 0, err
	}
	chk, err := e.Agent.JavaCheck(ctx, auth, JavaCheckReq{Role: "fe", SoftwarePath: nodeSoftwarePath(e.Store, cl, n), JDKMin: min, JDKMax: max, RequireCompiler: true})
	if err != nil {
		return jdkDecision{}, 0, 0, err
	}
	if chk.CompilerOK == nil {
		return jdkDecision{}, 0, 0, fmt.Errorf("目标 Node Agent 不支持 javac 验证，请更新")
	}
	if !*chk.CompilerOK {
		chk.SystemMajor = 0
		chk.SystemMessage = "系统 java / javac 缺失或不匹配"
	}
	var pkg *ossJDK
	var prefix string
	if !jdkReady(chk, min, max) && pickJavaCandidate(chk, min, max) == nil {
		pkg, prefix = e.findOSSJDK(ctx, min, max)
	}
	d := decideJDK(n.Host, rel.Version, chk, min, max, pkg, prefix)
	d.Message = strings.ReplaceAll(d.Message, "升级时", "安装 FE 时")
	if d.Status == jdkFail {
		return d, min, max, fmt.Errorf("%s", d.Message)
	}
	return d, min, max, nil
}

func (e *Engine) stepPrepareFE(ctx context.Context, cl *store.SrCluster, n *store.SrNode, s *store.SrChangeStep) error {
	if n == nil || n.Component != "fe" {
		return fmt.Errorf("缺少目标 FE")
	}
	if e.Cfg.DryRun {
		s.LogText = "dry-run: 检查 JDK 并准备 FE 前台服务"
		return nil
	}
	if err := e.checkMaintenanceAgent(n); err != nil {
		return err
	}
	if _, err := e.feService(ctx, cl, n, "inspect", "", s.ChangeID); err != nil {
		return err
	}
	auth, err := e.agentAuth(n.AgentID)
	if err != nil {
		return err
	}
	n.SoftwarePath = nodeSoftwarePath(e.Store, cl, n)
	n.SystemdUnit = feUnit(cl, n)
	if _, err = e.Agent.EnsureFS(ctx, auth, EnsureFSReq{Paths: []string{filepath.Dir(n.SoftwarePath)}, ChangeID: s.ChangeID, StepID: s.ID}); err != nil {
		return err
	}
	if err = e.installRoleArtifact(ctx, cl, auth, "fe", n.SoftwarePath, s); err != nil {
		return err
	}
	conf, err := e.ApplyConfToNode(ctx, cl, n, s.ChangeID, s.ID)
	if err != nil {
		return fmt.Errorf("写入 fe.conf: %w", err)
	}
	s.LogText = conf
	d, min, max, err := e.FEJDKPlan(ctx, cl, n)
	if err != nil {
		return err
	}
	s.LogText += "\n" + d.Message
	if d.Status == jdkInstall {
		msg, x := e.installJDK(ctx, n.AgentID, d, JavaInstallReq{RequireCompiler: true, Min: min, Max: max})
		if x != nil {
			return x
		}
		s.LogText += "\n" + msg
		check, _, _, x := e.FEJDKPlan(ctx, cl, n)
		if x != nil {
			return x
		}
		if check.Status != jdkOK {
			return fmt.Errorf("JDK 切换后复验失败：%s", check.Message)
		}
		s.LogText += "\n" + check.Message
	}
	if _, err = e.feService(ctx, cl, n, "prepare", "", s.ChangeID); err != nil {
		return err
	}
	return e.Store.UpdateSrNode(n)
}

func (e *Engine) startManagedFE(ctx context.Context, cl *store.SrCluster, n *store.SrNode, s *store.SrChangeStep, primary bool) (failure error) {
	if e.Cfg.DryRun {
		s.LogText = "dry-run: systemd 前台启动 FE"
		return nil
	}
	if err := e.checkMaintenanceAgent(n); err != nil {
		return err
	}
	auth, err := e.agentAuth(n.AgentID)
	if err != nil {
		return err
	}
	unit := feUnit(cl, n)
	var helper string
	if !primary {
		rows, x := e.feRows(ctx, cl)
		if x != nil {
			return x
		}
		t, x := feTarget(rows, n)
		if x != nil {
			return x
		}
		if t == nil || t.Role != feRole(n) {
			return fmt.Errorf("目标 FE 尚未加入成员列表或角色不匹配")
		}
		if !procTruthy(t.Join) {
			for _, r := range rows {
				if r.Role == "LEADER" && procTruthy(r.Alive) {
					if helper != "" {
						return fmt.Errorf("存在多个 Leader")
					}
					port := r.EditPort
					if port == "" {
						port = strconv.Itoa(cl.FeEditPort)
					}
					helper = net.JoinHostPort(r.Host, port)
				}
			}
			if helper == "" {
				return fmt.Errorf("未找到在线 Leader")
			}
		}
	}
	clean := func() error {
		c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, x := e.feService(c, cl, n, "clean", "", s.ChangeID)
		return x
	}
	defer func() {
		if failure != nil {
			if x := clean(); x != nil {
				failure = fmt.Errorf("%w，清理临时配置失败：%v", failure, x)
			}
			if diag := e.collectStartDiag(ctx, auth, cl, n, unit); diag != "" {
				failure = fmt.Errorf("%w\n%s", failure, diag)
			}
		}
	}()
	action, err := e.feService(ctx, cl, n, "arm", helper, s.ChangeID)
	if err != nil {
		return err
	}
	if action == "start" {
		if _, err = e.startUnitWithDiag(ctx, auth, cl, n, unit, "start", s); err != nil {
			return err
		}
	} else if action != "active" {
		return fmt.Errorf("未知 FE 启动状态 %q", action)
	}
	if primary {
		if cl.FeHost == "" {
			cl.FeHost = n.Host
			if err = e.Store.UpdateSrCluster(cl); err != nil {
				return err
			}
		}
		if err = e.stepWaitFEReady(ctx, cl, s); err != nil {
			return err
		}
	} else {
		err = e.waitForFEState(ctx, cl, func(rows []procVersionRow) error {
			t, x := feTarget(rows, n)
			if x != nil {
				return x
			}
			if t == nil || t.Role != feRole(n) || !procTruthy(t.Join) || !procTruthy(t.Alive) {
				return fmt.Errorf("等待 %s 加入并上线", n.Host)
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	if err = clean(); err != nil {
		return err
	}
	if _, err = e.feService(ctx, cl, n, "verify", "", s.ChangeID); err != nil {
		return err
	}
	if action == "active" {
		d, lo, hi, x := e.javaPlan(ctx, cl, n)
		if x != nil {
			return x
		}
		if d.Status != jdkOK {
			return fmt.Errorf("%s", d.Message)
		}
		if x = e.validateRuntime(ctx, cl, n, lo, hi); x != nil {
			return x
		}
	}
	if _, err = e.Agent.SystemdCtrl(ctx, auth, SystemdCtrlReq{Action: "enable", Unit: unit, ChangeID: s.ChangeID, StepID: s.ID}); err != nil {
		return err
	}
	n.Status = store.SrNodeReady
	s.LogText = "已验证 " + unit + " 前台主进程，永久配置不含 helper 和 daemon"
	return e.Store.SetSrPowerStatus(n.ID, n.Status)
}
