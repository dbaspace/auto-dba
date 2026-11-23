package dbdeploy

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"auto-dba/internal/dns"
	"auto-dba/internal/store"
)

const (
	dnsBinaryLocal  = "deploy/coredns/bin/coredns"
	dnsBinaryRemote = "/usr/local/auto-dba/dns/coredns"
	dnsCorefilePath = "/etc/auto-dba/dns/Corefile"
	dnsUnitName     = "auto-dba-coredns.service"
)

func (e *Engine) buildDNSSteps(nodes []store.DbDeployNode) []store.DbDeployChangeStep {
	var steps []store.DbDeployChangeStep
	seq := 0
	add := func(key, title, nodeID string) {
		seq++
		steps = append(steps, store.DbDeployChangeStep{Seq: seq, StepKey: key, Title: title, NodeID: nodeID})
	}
	add("agents_health", "探活全部 Db Agent", "")
	for _, n := range nodes {
		add("precheck_"+n.ID, "预检 "+n.Host, n.ID)
		add("install_"+n.ID, "安装 CoreDNS "+n.Host, n.ID)
		add("put_conf_"+n.ID, "写入 Corefile "+n.Host, n.ID)
		add("systemd_"+n.ID, "安装 systemd "+n.Host, n.ID)
		add("start_"+n.ID, "启动服务 "+n.Host, n.ID)
		add("heartbeat_"+n.ID, "确认心跳 "+n.Host, n.ID)
	}
	add("finalize", "完成", "")
	return steps
}

func (e *Engine) stepDNSPrecheck(ctx context.Context, cl *store.DbDeployCluster, n *store.DbDeployNode, step *store.DbDeployChangeStep) error {
	auth, err := e.agentAuthWithPassword(n.AgentID)
	if err != nil {
		return err
	}
	_, port, err := splitPort(cl)
	if err != nil {
		return err
	}
	resp, err := e.Agent.Exec(ctx, auth, map[string]any{
		"command": "dns_precheck",
		"payload": map[string]any{"port": port},
		"dry_run": e.Cfg.DryRun,
	})
	if err != nil {
		return err
	}
	if resp != nil && !resp.OK {
		msg := resp.Message
		if msg == "" {
			msg = "预检未通过"
		}
		return fmt.Errorf("%s", msg)
	}
	step.LogText = "precheck ok"
	if resp != nil && resp.Message != "" {
		step.LogText = resp.Message
	}
	return nil
}

func (e *Engine) stepDNSInstall(ctx context.Context, n *store.DbDeployNode, step *store.DbDeployChangeStep) error {
	raw, err := os.ReadFile(dnsBinaryLocal)
	if err != nil {
		return fmt.Errorf("本机没有 %s，请先执行 scripts/build_coredns.sh", dnsBinaryLocal)
	}
	auth, err := e.agentAuthWithPassword(n.AgentID)
	if err != nil {
		return err
	}
	_, err = e.Agent.FilePut(ctx, auth, map[string]any{
		"path": dnsBinaryRemote, "content_base64": base64.StdEncoding.EncodeToString(raw), "mode": "0755",
		"change_id": step.ChangeID, "step_id": step.ID,
	})
	if err != nil {
		return err
	}
	step.LogText = dnsBinaryRemote
	return nil
}

func (e *Engine) stepDNSCorefile(ctx context.Context, cl *store.DbDeployCluster, n *store.DbDeployNode, step *store.DbDeployChangeStep) error {
	opt, err := dns.ParseDeployOptions(cl.HaOptionsJSON)
	if err != nil {
		return err
	}
	body, err := dns.RenderCorefile(opt, e.Cfg.DNSNodeDB, e.Cfg.DNSNodeUser, e.Cfg.DNSNodePassword, n.Host)
	if err != nil {
		return err
	}
	auth, err := e.agentAuthWithPassword(n.AgentID)
	if err != nil {
		return err
	}
	_, err = e.Agent.FilePut(ctx, auth, map[string]any{
		"path": dnsCorefilePath, "content": body, "mode": "0600",
		"change_id": step.ChangeID, "step_id": step.ID,
	})
	if err != nil {
		return err
	}
	step.LogText = dnsCorefilePath
	return nil
}

func (e *Engine) stepDNSSystemd(ctx context.Context, n *store.DbDeployNode, step *store.DbDeployChangeStep) error {
	auth, err := e.agentAuthWithPassword(n.AgentID)
	if err != nil {
		return err
	}
	content := `[Unit]
Description=auto-dba CoreDNS
After=network.target

[Service]
ExecStart=` + dnsBinaryRemote + ` -conf ` + dnsCorefilePath + `
Restart=on-failure
LimitNOFILE=1048576

[Install]
WantedBy=multi-user.target
`
	_, err = e.Agent.SystemdInstall(ctx, auth, map[string]any{
		"unit_name": dnsUnitName, "content": content,
		"change_id": step.ChangeID, "step_id": step.ID, "dry_run": e.Cfg.DryRun,
	})
	if err != nil {
		return err
	}
	n.SystemdUnit = dnsUnitName
	_ = e.Store.UpsertDbDeployNode(n)
	step.LogText = dnsUnitName
	return nil
}

func (e *Engine) stepDNSHeartbeat(ctx context.Context, n *store.DbDeployNode, step *store.DbDeployChangeStep) error {
	if strings.TrimSpace(e.Cfg.DNSDSN) == "" {
		return fmt.Errorf("未配置 dns.dsn，无法确认心跳")
	}
	st, err := dns.Open(e.Cfg.DNSDSN, e.Cfg.DNSNodeUser, e.Cfg.DNSNodePassword, e.Cfg.DNSNodeDB)
	if err != nil {
		return err
	}
	defer st.Close()
	ip, err := st.WaitNode(ctx, n.Host, 30*time.Second)
	if err != nil {
		return err
	}
	if ip != "" && ip != n.HeartbeatIP {
		_ = e.Store.SetDbDeployNodeHeartbeatIP(n.ID, ip)
		n.HeartbeatIP = ip
	}
	step.LogText = "coredns 表已出现 " + n.Host
	if ip != "" && !strings.EqualFold(ip, n.Host) {
		step.LogText += "，心跳 IP " + ip
	}
	return nil
}

// DNSNode 已关联到 DNS 管理的节点：本平台部署就绪或接管的已有服务。
type DNSNode struct {
	NodeID      string `json:"node_id"`
	Host        string `json:"host"`
	HeartbeatIP string `json:"heartbeat_ip"`
	Port        int    `json:"port"`
	MetricsPort int    `json:"metrics_port"`
	AgentID     string `json:"-"`
	ClusterID   string `json:"cluster_id"`
	ClusterName string `json:"cluster_name"`
	Adopted     bool   `json:"adopted"`
}

// Matches 主机或心跳 IP 等于 key（不区分大小写）。
func (n DNSNode) Matches(key string) bool {
	key = strings.TrimSpace(key)
	if key == "" {
		return false
	}
	return strings.EqualFold(n.Host, key) || (n.HeartbeatIP != "" && strings.EqualFold(n.HeartbeatIP, key))
}

// DNSService 一条已关联的 DNS 服务及其节点。
type DNSService struct {
	Cluster store.DbDeployCluster
	Options dns.DeployOptions
	Port    int
	Nodes   []store.DbDeployNode
}

// DNSClusterLinked 部署成功过、或是接管的服务。
func DNSClusterLinked(cl *store.DbDeployCluster, opt dns.DeployOptions) bool {
	return opt.Adopted || opt.Linked || cl.Status == store.DbDeployStatusReady
}

// ListDNSServices 列出已关联到 DNS 管理的 DNS 集群。
func (e *Engine) ListDNSServices() ([]DNSService, error) {
	cls, err := e.Store.ListDbDeployClusters(store.DbDeployEngineDNS)
	if err != nil {
		return nil, err
	}
	out := []DNSService{}
	for i := range cls {
		cl := cls[i]
		opt, err := dns.ParseDeployOptions(cl.HaOptionsJSON)
		if err != nil || !DNSClusterLinked(&cl, opt) {
			continue
		}
		_, port, err := splitPort(&cl)
		if err != nil {
			continue
		}
		nodes, err := e.Store.ListDbDeployNodes(cl.ID)
		if err != nil {
			return nil, err
		}
		out = append(out, DNSService{Cluster: cl, Options: opt, Port: port, Nodes: nodes})
	}
	return out, nil
}

// ListDNSNodes 列出已关联服务的节点。
func (e *Engine) ListDNSNodes() ([]DNSNode, error) {
	svcs, err := e.ListDNSServices()
	if err != nil {
		return nil, err
	}
	var out []DNSNode
	for _, s := range svcs {
		for _, n := range s.Nodes {
			out = append(out, DNSNode{
				NodeID: n.ID, Host: n.Host, HeartbeatIP: n.HeartbeatIP, Port: s.Port, MetricsPort: s.Options.MetricsPort,
				AgentID: n.AgentID, ClusterID: s.Cluster.ID, ClusterName: s.Cluster.Name, Adopted: s.Options.Adopted,
			})
		}
	}
	return out, nil
}

// AdoptDNSInput 接管已有 DNS 的登记信息。主机可以填心跳 IP 或节点名。
type AdoptDNSInput struct {
	Name     string   `json:"name"`
	Hosts    []string `json:"hosts"`
	Listen   string   `json:"listen"`
	Upstream string   `json:"upstream"`
	AgentID  string   `json:"agent_id"`
	Remark   string   `json:"remark"`
}

// beatIPs 按主机查心跳 IP。未配置解析库或查询失败时返回空表，接管照常登记。
func (e *Engine) beatIPs(ctx context.Context, hosts []string) map[string]string {
	out := map[string]string{}
	if strings.TrimSpace(e.Cfg.DNSDSN) == "" {
		return out
	}
	st, err := dns.Open(e.Cfg.DNSDSN, e.Cfg.DNSNodeUser, e.Cfg.DNSNodePassword, e.Cfg.DNSNodeDB)
	if err != nil {
		return out
	}
	defer st.Close()
	for _, h := range hosts {
		if ip, err := st.NodeIP(ctx, h); err == nil && ip != "" {
			out[h] = ip
		}
	}
	return out
}

// AdoptDNS 登记已有 DNS 服务：直接记为就绪，不提交安装变更单，不改写节点上的 Corefile。
func (e *Engine) AdoptDNS(ctx context.Context, in AdoptDNSInput, tenantID, operator string) (*store.DbDeployCluster, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return nil, fmt.Errorf("请填写服务名称")
	}
	var hosts []string
	seen := map[string]bool{}
	for _, h := range in.Hosts {
		h = strings.TrimSpace(h)
		if h == "" || seen[strings.ToLower(h)] {
			continue
		}
		seen[strings.ToLower(h)] = true
		hosts = append(hosts, h)
	}
	if len(hosts) == 0 {
		return nil, fmt.Errorf("请填写或选择节点")
	}
	listen := strings.TrimSpace(in.Listen)
	if listen == "" {
		listen = "0.0.0.0:53"
	}
	raw, err := json.Marshal(dns.DeployOptions{Listen: listen, Upstream: strings.TrimSpace(in.Upstream), Adopted: true})
	if err != nil {
		return nil, err
	}
	if _, err := dns.ParseDeployOptions(string(raw)); err != nil {
		return nil, err
	}
	agentID := strings.TrimSpace(in.AgentID)
	if agentID != "" {
		if a, err := e.Store.GetDbDeployAgent(agentID); err != nil || a == nil {
			return nil, fmt.Errorf("DB Agent 不存在")
		}
	}
	ips := e.beatIPs(ctx, hosts)
	linked, err := e.ListDNSNodes()
	if err != nil {
		return nil, err
	}
	claimed := map[string]bool{}
	for _, h := range hosts {
		keys := []string{h}
		if ip := ips[h]; ip != "" {
			keys = append(keys, ip)
		}
		for _, k := range keys {
			for _, n := range linked {
				if n.Matches(k) {
					return nil, fmt.Errorf("%s 已属于服务「%s」", h, n.ClusterName)
				}
			}
			if claimed[strings.ToLower(k)] {
				return nil, fmt.Errorf("%s 与本次其它节点是同一个心跳 IP", h)
			}
		}
		for _, k := range keys {
			claimed[strings.ToLower(k)] = true
		}
	}
	topo := store.DbDeployTopoStandalone
	if len(hosts) > 1 {
		topo = store.DbDeployTopoMultiNode
	}
	remark := strings.TrimSpace(in.Remark)
	if remark == "" {
		remark = "接管已有 DNS"
	}
	cl := &store.DbDeployCluster{
		TenantID: tenantID, Engine: store.DbDeployEngineDNS, Name: name, Topology: topo, DeployKind: store.DbDeployKindSelf,
		HaOptionsJSON: string(raw), Status: store.DbDeployStatusReady, Remark: remark, CreatedBy: operator, UpdatedBy: operator,
	}
	if err := e.Store.UpsertDbDeployCluster(cl); err != nil {
		return nil, err
	}
	for _, h := range hosts {
		n := &store.DbDeployNode{ClusterID: cl.ID, Role: "dns", Host: h, AgentID: agentID, Status: store.DbNodeReady, Remark: remark}
		if err := e.Store.UpsertDbDeployNode(n); err != nil {
			_ = e.Store.DeleteDbDeployCluster(cl.ID)
			return nil, err
		}
		if ip := ips[h]; ip != "" {
			_ = e.Store.SetDbDeployNodeHeartbeatIP(n.ID, ip)
		}
	}
	return cl, nil
}

// ReleaseDNS 解除接管：只删登记，不停进程，不动解析记录。本平台部署的服务不在这里删除。
func (e *Engine) ReleaseDNS(id string) error {
	cl, err := e.Store.GetDbDeployCluster(id)
	if err != nil {
		return err
	}
	if cl == nil || cl.Engine != store.DbDeployEngineDNS {
		return fmt.Errorf("服务不存在")
	}
	opt, err := dns.ParseDeployOptions(cl.HaOptionsJSON)
	if err != nil {
		return err
	}
	if !opt.Adopted {
		return fmt.Errorf("本平台部署的服务请在集群部署中维护")
	}
	return e.Store.DeleteDbDeployCluster(cl.ID)
}

// DNSQuery 经节点上的 db-agent 向该节点自身内网 IP 查询，来源 IP 即节点地址。返回 agent 给出的 JSON。
func (e *Engine) DNSQuery(ctx context.Context, host, name, qtype string) (string, error) {
	nodes, err := e.ListDNSNodes()
	if err != nil {
		return "", err
	}
	for _, n := range nodes {
		if !n.Matches(host) {
			continue
		}
		if strings.TrimSpace(n.AgentID) == "" {
			return "", fmt.Errorf("节点 %s 未绑定 Db Agent", n.Host)
		}
		auth, err := e.agentAuthWithPassword(n.AgentID)
		if err != nil {
			return "", err
		}
		resp, err := e.Agent.Exec(ctx, auth, map[string]any{
			"command": "dns_query",
			"payload": map[string]any{"server": net.JoinHostPort(n.Host, strconv.Itoa(n.Port)), "name": name, "type": qtype},
		})
		if err != nil {
			return "", err
		}
		if resp == nil || !resp.OK {
			msg := "节点查询失败"
			if resp != nil && resp.Message != "" {
				msg = resp.Message
			}
			return "", fmt.Errorf("%s", msg)
		}
		return resp.Message, nil
	}
	return "", fmt.Errorf("%s 不是已部署的 DNS 节点", host)
}

func splitPort(cl *store.DbDeployCluster) (string, int, error) {
	opt, err := dns.ParseDeployOptions(cl.HaOptionsJSON)
	if err != nil {
		return "", 0, err
	}
	listen := strings.TrimSpace(opt.Listen)
	i := strings.LastIndex(listen, ":")
	if i <= 0 {
		return "", 0, fmt.Errorf("监听地址须为 host:port")
	}
	var port int
	if _, err := fmt.Sscanf(listen[i+1:], "%d", &port); err != nil || port < 1 || port > 65535 {
		return "", 0, fmt.Errorf("监听端口无效")
	}
	return listen[:i], port, nil
}
