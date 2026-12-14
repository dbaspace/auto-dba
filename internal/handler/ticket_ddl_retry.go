package handler

import (
	"fmt"
	"strings"

	"auto-dba/internal/ticketexec"
)

// ddlExecOutcomeSummary 有成功也有失败时的汇总。全成功或全失败返回空，交给原有文案。
func ddlExecOutcomeSummary(okN, failN int) string {
	if okN > 0 && failN > 0 {
		return fmt.Sprintf("部分分库执行失败，成功 %d 个库，失败 %d 个库", okN, failN)
	}
	return ""
}

// ddlSourceSeen 本单上次执行已经碰到过这个库。重试时继续按语句跳过，不因逻辑 SHA256 整库跳过。
func ddlSourceSeen(prev *ticketexec.Result, instanceID, dbName string) bool {
	if prev == nil {
		return false
	}
	dbName = strings.TrimSpace(dbName)
	for _, r := range prev.Records {
		if strings.TrimSpace(r.InstanceID) != strings.TrimSpace(instanceID) {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(r.DB), dbName) {
			return true
		}
	}
	return false
}

// ddlDoneSource 上次执行中某数据源的结果；重试时原样带入，保证再次重试仍能识别。
func ddlDoneSource(prev *ticketexec.Result, instanceID, dbName string, stmtN int) *ticketexec.Result {
	if prev == nil || stmtN <= 0 {
		return nil
	}
	dbName = strings.TrimSpace(dbName)
	var recs []ticketexec.Record
	for _, r := range prev.Records {
		if strings.TrimSpace(r.InstanceID) != instanceID {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(r.DB), dbName) {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(r.Status), "failed") {
			return nil
		}
		recs = append(recs, r)
	}
	if len(recs) == 0 {
		return nil
	}
	host := strings.TrimSpace(recs[0].Host)
	var stat *ticketexec.TargetStat
	for i := range prev.TargetStats {
		st := &prev.TargetStats[i]
		if strings.TrimSpace(st.Host) == host && strings.TrimSpace(st.DB) == strings.TrimSpace(dbName) {
			stat = st
			break
		}
	}
	success := 0
	if stat != nil {
		if stat.Failed > 0 {
			return nil
		}
		success = stat.Success
	} else {
		for _, r := range recs {
			if strings.EqualFold(strings.TrimSpace(r.Status), "success") && !strings.HasPrefix(r.SQL, ticketexec.CleanupRecordPrefix) {
				success++
			}
		}
	}
	// 必须每条语句都成功；部分成功的库仍从第 1 条重新执行
	if success != stmtN {
		return nil
	}
	carried := &ticketexec.Result{Success: true, Records: recs, SuccessCount: stmtN, Compacted: prev.Compacted}
	if stat != nil {
		carried.TargetStats = []ticketexec.TargetStat{*stat}
	}
	return carried
}
