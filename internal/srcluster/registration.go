package srcluster

import (
	"auto-dba/internal/store"
	"context"
	"fmt"
	"sort"
	"strings"
)

func observedIdentity(rows []procVersionRow) string {
	if len(rows) == 0 {
		return ""
	}
	key := rows[0].ClusterID
	for _, r := range rows {
		if r.ClusterID != key {
			return ""
		}
	}
	if key == "NULL" || key == "-" || key == "0" {
		return ""
	}
	return key
}
func (e *Engine) RegistrationIdentity(ctx context.Context, cl *store.SrCluster) string {
	rows, _ := e.feRows(ctx, cl)
	return observedIdentity(rows)
}

// Discover a reachable entry even if the original bootstrap host is down.
func (e *Engine) AlignRegistration(ctx context.Context, cl *store.SrCluster, nodes []store.SrNode) (string, []string, error) {
	if e.Cfg.DryRun {
		return "", nil, nil
	}
	var rows []procVersionRow
	var err error
	for _, host := range feLiveQueryHosts(cl, nodes) {
		cl.FeHost = host
		rows, err = e.probeFrontends(ctx, cl, nodes)
		if err == nil && len(rows) > 0 {
			break
		}
	}
	if err != nil || len(rows) == 0 {
		return "", nil, fmt.Errorf("未能读取实际 FE 成员 %v", err)
	}
	warns := alignRegisteredFERoles(nodes, rows)
	voters := feHealth(rows).Voters
	if voters == 0 {
		return "", nil, fmt.Errorf("未探测到投票 FE")
	}
	if voters%2 == 0 {
		warns = append(warns, fmt.Sprintf("已登记 %d 个投票 FE，多数派 %d，请关注可用性", voters, voters/2+1))
	}
	primary := -1
	for i := range nodes {
		n := &nodes[i]
		if n.Component != "fe" {
			continue
		}
		n.IsPrimaryFE = false
		n.Status = "detached"
		for _, r := range rows {
			if !hostsEqual(r.Host, n.Host) {
				continue
			}
			if r.Role == "LEADER" || primary < 0 && r.Role == "FOLLOWER" {
				primary = i
			}
			n.Status = store.SrNodeReady
			if !procTruthy(r.Alive) {
				n.Status = store.SrNodeStopped
			}
			if r.EditPort != "" {
				fmt.Sscanf(r.EditPort, "%d", &n.EditPort)
			}
			if r.HTTPPort > 0 {
				n.HTTPPort = r.HTTPPort
			}
		}
	}
	if primary < 0 {
		return "", nil, fmt.Errorf("请导入至少一个实际投票 FE")
	}
	nodes[primary].IsPrimaryFE = true
	if nodes[primary].Status != store.SrNodeStopped {
		cl.FeHost = nodes[primary].Host
	}
	return observedIdentity(rows), warns, nil
}

type MembershipPreview struct {
	Key     string         `json:"key"`
	Missing []store.SrNode `json:"missing"`
	Extra   []string       `json:"extra"`
	Members []string       `json:"members"`
}

func (e *Engine) PreviewFEMembers(ctx context.Context, cl *store.SrCluster) (MembershipPreview, error) {
	var p MembershipPreview
	rows, err := e.feRows(ctx, cl)
	if err != nil {
		return p, err
	}
	key := observedIdentity(rows)
	saved, err := e.Store.SrIdentity(cl.ID)
	if err != nil || key == "" || saved != "" && key != saved {
		return p, fmt.Errorf("无法确认 StarRocks ClusterId，禁止清理")
	}
	nodes, err := e.Store.ListSrNodes(cl.ID)
	if err != nil {
		return p, err
	}
	leaders, known := 0, 0
	seen := map[string]bool{}
	for _, r := range rows {
		if r.Host == "" || r.EditPort == "" || seen[strings.ToLower(r.Host)] {
			return p, fmt.Errorf("实时成员地址不完整或重复")
		}
		seen[strings.ToLower(r.Host)] = true
		if r.Role == "LEADER" && procTruthy(r.Alive) {
			leaders++
		}
		found := false
		for _, n := range nodes {
			if n.Component == "fe" && hostsEqual(n.Host, r.Host) {
				if n.EditPort > 0 && fmt.Sprint(n.EditPort) != r.EditPort {
					return p, fmt.Errorf("成员端口不匹配 %s", r.Host)
				}
				found = true
				if r.Role == "LEADER" || r.Role == "FOLLOWER" {
					known++
				}
				break
			}
		}
		if !found {
			p.Extra = append(p.Extra, voterAddress(r))
		}
		p.Members = append(p.Members, voterAddress(r)+" "+r.Role+" "+r.MemberName)
	}
	if leaders != 1 || known < 1 || saved == "" && known < 2 {
		return p, fmt.Errorf("无法核实当前 Leader 或已登记的投票成员，请检查集群身份")
	}
	sort.Strings(p.Members)
	p.Key = key + "|" + strings.Join(p.Members, ",")
	for _, n := range nodes {
		if n.Component != "fe" || n.Status == store.SrNodePending {
			continue
		}
		found := false
		for _, r := range rows {
			if hostsEqual(n.Host, r.Host) {
				found = true
				break
			}
		}
		if !found {
			p.Missing = append(p.Missing, n)
		}
	}
	return p, nil
}
func (e *Engine) CleanMissingFE(ctx context.Context, cl *store.SrCluster, target store.SrNode, key, who string) ([]string, error) {
	unlock, ok, err := e.Store.TryAdvisoryLock(ctx, "sr-fe:"+cl.ID)
	if err != nil || !ok {
		return nil, fmt.Errorf("集群变更中，稍后再试")
	}
	defer unlock()
	if err = e.rejectIfActiveFEChange(cl.ID); err != nil {
		return nil, err
	}
	if err = e.Store.SrRegistrationBusy(cl.ID); err != nil {
		return nil, err
	}
	p, err := e.PreviewFEMembers(ctx, cl)
	if err != nil {
		return nil, err
	}
	if p.Key != key || len(p.Extra) > 0 {
		return nil, fmt.Errorf("成员已变化或有未登记地址，请重新核实")
	}
	for _, n := range p.Missing {
		if n.ID != target.ID || n.Host != target.Host || n.EditPort != target.EditPort || n.IsPrimaryFE || hostsEqual(n.Host, cl.FeHost) {
			continue
		}
		r, x := e.Store.Exec("UPDATE tbl_sr_nodes SET status='archived' WHERE cluster_id=? AND id=? AND host=? AND edit_port=? AND status=? AND updated_at=?", cl.ID, n.ID, n.Host, n.EditPort, n.Status, n.UpdatedAt)
		if x != nil {
			return nil, x
		}
		if count, _ := r.RowsAffected(); count != 1 {
			return nil, fmt.Errorf("登记记录已变化")
		}
		result := e.SyncRegistry(cl, []store.SrNode{n}, who, false)
		return result.Warnings, nil
	}
	return nil, fmt.Errorf("目标仍在成员列表、是连接入口或记录已变化")
}
