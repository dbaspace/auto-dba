package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"auto-dba/internal/sqlcheck"
)

// This is an intent event, never an isolation or transfer decision.
const HistoricalIntent = "historical_intent"

func HistoricalIntentValues(previous string) []string {
	values := []string{"已废弃", "仅测试", "暂缓", ""}
	return slices.DeleteFunc(values, func(s string) bool { return s == previous })
}

// A production-only reassignment cannot establish a transfer of the test database.
func (o DDLOwnership) TransferredTest(original string, version int) bool {
	if o.Problem != "" || original == "" || o.Recipient == "" || o.Recipient == original || version < 0 || (version == 0 && o.LegacyProof == "") {
		return false
	}
	found := false
	for _, d := range o.Targets {
		if d.Production {
			continue
		}
		if d.ID == "" || d.Instance == "" || d.Name == "" || d.Owner != o.Recipient || d.AuditID == "" {
			return false
		}
		found = true
	}
	return found
}

// Unversioned DDL requires the original SQL and a complete successful trace
// on every stable registration. A name, status or logical SQL hash alone cannot
// distinguish execution on another database or a changed SQL literal.
func legacyIntentProof(raw, submitted, trace string, targets []DDLRegistration) (string, string) {
	const prefix = "历史单无版本号，"
	statements := sqlcheck.SplitSQL(raw)
	if len(statements) == 0 {
		return "", prefix + "缺少原工单 SQL"
	}
	var result struct {
		Success, Skipped, Compacted bool
		RolledBack                  bool `json:"rolled_back"`
		Failed                      int  `json:"fail_count"`
		Count                       int  `json:"success_count"`
		Records                     []struct {
			Instance        string `json:"instance_id"`
			DB, SQL, Status string
		} `json:"records"`
	}
	start, err := time.Parse(time.RFC3339, submitted)
	end, endErr := time.Parse(time.RFC3339, executionEnd(trace))
	if err != nil || endErr != nil || end.Before(start) {
		return "", prefix + "无法核实原执行结束时间"
	}
	if json.Unmarshal([]byte(trace), &result) != nil || !result.Success || result.Skipped || result.Compacted || result.RolledBack || result.Failed != 0 ||
		len(result.Records) == 0 || result.Count != 0 && result.Count != len(result.Records) {
		return "", prefix + "缺少完整的逐库成功执行记录"
	}
	type key struct{ inst, name string }
	positions := map[key]int{}
	for _, d := range targets {
		if d.ID == "" || d.Instance == "" || d.Name == "" {
			return "", prefix + "无法核实原登记库"
		}
		positions[key{d.Instance, d.Name}] = 0
	}
	if len(positions) == 0 || len(positions) != len(targets) {
		return "", prefix + "未找到唯一的实际测试目标"
	}
	for _, rec := range result.Records {
		if rec.Instance == "" && len(targets) == 1 {
			rec.Instance = targets[0].Instance
		}
		k := key{rec.Instance, rec.DB}
		n, ok := positions[k]
		if !ok || rec.Status != "success" {
			return "", prefix + "执行记录与原测试目标不一致"
		}
		parts := sqlcheck.SplitSQL(rec.SQL)
		if len(parts) == 0 || n+len(parts) > len(statements) || !slices.Equal(parts, statements[n:n+len(parts)]) {
			return "", prefix + "原工单 SQL 与执行明细不一致"
		}
		positions[k] += len(parts)
	}
	for _, n := range positions {
		if n != len(statements) {
			return "", prefix + "部分目标缺少完整的成功记录"
		}
	}
	digest := sha256.New()
	for _, s := range []string{raw, submitted, trace} {
		fmt.Fprintf(digest, "%d:%s", len(s), s)
	}
	return fmt.Sprintf("%x", digest.Sum(nil)), ""
}

// Recheck inside the ordinary writer's transaction. A transfer between
// opening the dialog and appending the event must require a fresh preview.
func guardOrdinaryIntent(tx *sql.Tx, e DDLEvent) error {
	var owner string
	err := tx.QueryRow(`SELECT COALESCE((
 SELECT NULLIF(TRIM(d.tenant_id),'') FROM tbl_databases d
 WHERE d.instance_id=t.instance_id AND d.db_name=t.db_name FOR SHARE
 ),i.tenant_id,'') FROM tbl_issues t JOIN tbl_instances i ON i.id=t.instance_id
 WHERE t.id=$1 AND t.tenant_id=$2 AND t.issue_type='ddl' AND t.status='executed'
 FOR SHARE OF t,i`, e.TestID, e.TenantID).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && (owner == "" || owner != e.TenantID)) {
		return ErrReleaseChanged
	}
	return err
}
