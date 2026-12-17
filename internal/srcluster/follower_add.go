package srcluster

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"auto-dba/internal/nodecheck"
	"auto-dba/internal/store"
)

// Journal positions are independent samples. Never wait for equality on ADD.
func followerJournalSummary(rows []procVersionRow, leader int64, parseErr error) string {
	if parseErr != nil || leader < 0 {
		return "Leader 日志位置未知"
	}
	var details []string
	for _, r := range rows {
		if r.Role != "FOLLOWER" {
			continue
		}
		id, err := strconv.ParseInt(r.ReplayedJournalID, 10, 64)
		if err != nil || id < 0 {
			details = append(details, r.Host+" 日志位置未知")
		} else if id < leader {
			details = append(details, fmt.Sprintf("%s 落后 %d", r.Host, leader-id))
		}
	}
	return strings.Join(details, "，")
}

func reportFollowerChecks(res *nodecheck.Result, p FECheck, err error) {
	if err != nil {
		key := p.failedCheck
		if key == "" {
			key = "fe_topology"
		}
		res.Set(key, false, err.Error())
		return
	}
	res.Set("fe_count", true, fmt.Sprintf("实时投票成员 %d → %d，新增 FOLLOWER", p.Voters, p.After))
	res.Add("fe_leader", true, p.leaderHost+" 在线")
	res.Add("fe_quorum", true, fmt.Sprintf("扩容前在线 %d/%d，多数派要求 %d", p.onlineBefore, p.Voters, p.Voters/2+1))
	if p.Journal != "" {
		res.Warn("fe_journal", p.Journal+"，不影响扩容")
	} else {
		res.Add("fe_journal", true, "未发现日志落后")
	}
}

func verifyAddedFollower(rows []procVersionRow, n *store.SrNode) (FECheck, error) {
	t, err := feTarget(rows, n)
	if err != nil {
		return FECheck{}, err
	}
	if t == nil {
		return FECheck{}, fmt.Errorf("等待新增 FE %s 出现在成员列表中", n.Host)
	}
	if t.Role != "FOLLOWER" {
		return FECheck{}, fmt.Errorf("新增 FE %s 当前角色 %s，预期 FOLLOWER", n.Host, t.Role)
	}
	if !procTruthy(t.Join) {
		return FECheck{}, fmt.Errorf("等待新增 Follower %s 加入集群（Join=%q）", n.Host, t.Join)
	}
	if !procTruthy(t.Alive) {
		return FECheck{}, fmt.Errorf("等待新增 Follower %s 上线", n.Host)
	}
	return evaluateFEPolicy(rows, n, "recovered", feVerifyAddition)
}

func (e *Engine) waitAddedFollower(ctx context.Context, cl *store.SrCluster, n *store.SrNode, s *store.SrChangeStep) error {
	target := *n
	if target.EditPort == 0 {
		target.EditPort = cl.FeEditPort
	}
	return e.waitForFEState(ctx, cl, func(rows []procVersionRow) error {
		p, err := verifyAddedFollower(rows, &target)
		if err != nil {
			return err
		}
		s.LogText = fmt.Sprintf("Follower %s 已加入且在线，Leader %s，在线投票 FE %d/%d", target.Host, p.leaderHost, p.Online, p.Voters)
		if p.Journal != "" {
			s.LogText += "，日志仅供参考：" + p.Journal
		}
		return nil
	})
}
