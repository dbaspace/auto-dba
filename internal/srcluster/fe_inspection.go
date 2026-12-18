package srcluster

import (
	"auto-dba/internal/store"
	"context"
	"fmt"
	"strings"
	"time"
)

type FEInspection struct {
	Home     string `json:"home"`
	Source   string `json:"source"`
	State    string `json:"state"`
	PID      int    `json:"pid"`
	Java     string `json:"java"`
	Major    int    `json:"major"`
	Verified bool   `json:"verified"`
	Conflict bool   `json:"conflict"`
}

func (e *Engine) inspectFE(ctx context.Context, cl *store.SrCluster, n *store.SrNode) (info FEInspection, err error) {
	if n == nil || n.Component != "fe" || cl == nil {
		return info, fmt.Errorf("非 FE 目标")
	}
	if err = e.checkMaintenanceAgent(n); err != nil {
		return
	}
	a, err := e.agentAuth(n.AgentID)
	if err != nil {
		return
	}
	c, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, err = e.Agent.doJSON(c, "POST", a, "/v1/sr/fe/inspect", map[string]string{"unit": feUnit(cl, n), "home": nodeSoftwarePath(e.Store, cl, n)}, &info)
	return
}
func (e *Engine) verifyHome(ctx context.Context, cl *store.SrCluster, n *store.SrNode) error {
	if e.Cfg.DryRun || n.Component != "fe" {
		return nil
	}
	info, err := e.inspectFE(ctx, cl, n)
	if err != nil {
		return fmt.Errorf("无法验证 FE 目录，请检查 Node Agent：%w", err)
	}
	if !info.Verified || info.Conflict || info.Home != strings.TrimRight(nodeSoftwarePath(e.Store, cl, n), "/") {
		return fmt.Errorf("FE 软件目录未验证或不一致，登记 %s，探测 %s，请先重新探测目录", nodeSoftwarePath(e.Store, cl, n), info.Home)
	}
	return nil
}

func (e *Engine) EnrichLayout(ctx context.Context, cl *store.SrCluster, nodes []store.SrNode, out *LayoutProbeResult) {
	out.FeSoftwareBase = ""
	for i := range nodes {
		n := nodes[i]
		if n.Component != "fe" {
			continue
		}
		f := findLayoutFE(out.FENodes, n.Host)
		if f == nil {
			out.FENodes = append(out.FENodes, LayoutFENode{Host: n.Host})
			f = &out.FENodes[len(out.FENodes)-1]
		}
		f.Source = "未验证"
		if f.SoftwareBase != "" {
			f.Source = "SQL 推断，未验证"
		}
		if n.SoftwarePath == "" && f.SoftwareBase != "" {
			n.SoftwarePath = f.SoftwareBase + "/fe"
		}
		if n.AgentID == "" {
			continue
		}
		info, x := e.inspectFE(ctx, cl, &n)
		if x != nil {
			out.Warnings = append(out.Warnings, n.Host+" Agent 未能验证，请检查绑定及版本")
			continue
		}
		if info.Conflict {
			f.Source = "systemd 与进程目录冲突"
			f.SoftwareBase = ""
			continue
		}
		if !info.Verified {
			f.Source = "文件验证失败"
			f.SoftwareBase = ""
			continue
		}
		f.SoftwareBase = strings.TrimSuffix(info.Home, "/fe")
		f.Source = info.Source
		f.Verified = true
		f.ClearSoftware = false
	}
	for _, f := range out.FENodes {
		if !f.Verified {
			return
		}
	}
	assignFEProbeSummary(out, false)
}

func (e *Engine) CheckInstalledJDK(ctx context.Context, cl *store.SrCluster, n *store.SrNode) (string, error) {
	if err := e.verifyHome(ctx, cl, n); err != nil {
		return "", err
	}
	d, lo, hi, err := e.javaPlan(ctx, cl, n)
	if err != nil {
		return "", err
	}
	info, x := e.inspectFE(ctx, cl, n)
	if x != nil {
		return "", x
	}
	report := d.Message
	if info.PID > 0 {
		report += fmt.Sprintf("。MainPID %d，实际 JVM %s，主版本 %d", info.PID, info.Java, info.Major)
		if !jdkInRange(info.Major, lo, hi) {
			report += "（运行版本不符或未知，切换系统 Java 不会更改已运行进程）"
		}
	}
	return report, nil
}
func (e *Engine) RepairJDK(ctx context.Context, cl *store.SrCluster, n *store.SrNode, approved string) (string, error) {
	if e.Cfg.DryRun {
		return "", fmt.Errorf("演练模式不能切换 Java")
	}
	release, ok, x := e.Store.TryAdvisoryLock(ctx, "sr-fe:"+cl.ID)
	if x != nil || !ok {
		return "", fmt.Errorf("FE 正在变更")
	}
	defer release()
	if err := e.rejectIfActiveFEChange(cl.ID); err != nil {
		return "", err
	}
	current, x := e.Store.GetSrNode(n.ID)
	if x != nil || current == nil || current.ClusterID != cl.ID || current.Component != "fe" || current.Host != n.Host || current.AgentID != n.AgentID || current.SystemdUnit != n.SystemdUnit || current.SoftwarePath != n.SoftwarePath {
		return "", fmt.Errorf("目标主机或路径已变化")
	}
	if err := e.verifyHome(ctx, cl, current); err != nil {
		return "", err
	}
	d, lo, hi, x := e.javaPlan(ctx, cl, current)
	if x != nil {
		return "", x
	}
	if d.Status == jdkOK {
		return d.Message, nil
	}
	if approved != d.Message {
		return "", fmt.Errorf("JDK 选择计划已变化，请重新提交")
	}
	msg, x := e.installJDK(ctx, current.AgentID, d, JavaInstallReq{RequireCompiler: true, Min: lo, Max: hi})
	if x != nil {
		return "", x
	}
	check, _, _, x := e.javaPlan(ctx, cl, current)
	if x != nil {
		return "", x
	}
	if check.Status != jdkOK {
		return "", fmt.Errorf("复验失败 %s", check.Message)
	}
	return msg + "；" + check.Message + "；未重启 FE", nil
}
func (e *Engine) validateRuntime(ctx context.Context, cl *store.SrCluster, n *store.SrNode, lo, hi int) error {
	for i := 0; i < 10; i++ {
		info, x := e.inspectFE(ctx, cl, n)
		if x != nil {
			return x
		}
		if info.Major > 0 && info.PID > 0 {
			if !jdkInRange(info.Major, lo, hi) {
				return fmt.Errorf("FE 实际运行 JDK %d (%s)，要求 %s", info.Major, info.Java, JDKRangeText(lo, hi))
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return fmt.Errorf("无法核实 FE 主进程的 JVM 版本，请检查 MainPID 和 JDK release 文件")
}
func (e *Engine) JDKRepairPlan(ctx context.Context, cl *store.SrCluster, n *store.SrNode) (string, error) {
	if err := e.verifyHome(ctx, cl, n); err != nil {
		return "", err
	}
	d, _, _, err := e.javaPlan(ctx, cl, n)
	if err != nil {
		return "", err
	}
	if d.Status == jdkOK {
		return "", fmt.Errorf("系统 JDK 已满足要求，无需切换")
	}
	return d.Message, nil
}

func (e *Engine) ApplySelectedPaths(ctx context.Context, cl *store.SrCluster, nodes []store.SrNode, res *LayoutProbeResult, selected map[string]string, actor string) error {
	unlock, ok, x := e.Store.TryAdvisoryLock(ctx, "sr-fe:"+cl.ID)
	if x != nil || !ok {
		return fmt.Errorf("集群变更中")
	}
	defer unlock()
	if err := e.rejectIfActiveFEChange(cl.ID); err != nil {
		return err
	}
	var updates []store.SrNode
	var audit []string
	for _, n := range nodes {
		want, ok := selected[n.ID]
		if !ok {
			continue
		}
		old := n.SoftwarePath + "|" + n.DataRoot
		if n.Component == "fe" {
			f := findLayoutFE(res.FENodes, n.Host)
			if f == nil || !f.Verified || f.SoftwareBase == "" {
				return fmt.Errorf("%s 未验证", n.Host)
			}
			n.SoftwarePath = f.SoftwareBase + "/fe"
		} else {
			b := findLayoutBE(res.BENodes, n.Host)
			if b == nil {
				return fmt.Errorf("%s 未探测", n.Host)
			}
			if b.SoftwareBase != "" {
				n.SoftwarePath = b.SoftwareBase + "/be"
			}
			if b.DataRoot != "" {
				n.DataRoot = b.DataRoot
			}
		}
		change := old + " → " + n.SoftwarePath + "|" + n.DataRoot
		if change != want {
			return fmt.Errorf("%s 路径已变化，请重新预览", n.Host)
		}
		audit = append(audit, n.Host+" "+change)
		updates = append(updates, n)
	}
	if len(updates) != len(selected) {
		return fmt.Errorf("节点已变化")
	}
	if err := e.Store.SaveSrPaths(cl.ID, updates); err != nil {
		return err
	}
	return e.Store.AppendTenantAudit(cl.TenantID, actor, "sr.paths.update", cl.ID+" "+strings.Join(audit, "；"))
}
