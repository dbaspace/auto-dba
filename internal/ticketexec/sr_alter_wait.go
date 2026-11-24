package ticketexec

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const srAlterPollInterval = 2 * time.Second

var srAlterTableRe = regexp.MustCompile("(?is)^alter\\s+table\\s+(?:if\\s+exists\\s+)?(`[^`]+`|[A-Za-z0-9_$]+)(?:\\s*\\.\\s*(`[^`]+`|[A-Za-z0-9_$]+))?")

// parseSRAlterTable 取出 ALTER TABLE 的库名和表名。未写库名时 schema 为空。
func parseSRAlterTable(stmt string) (schema, table string, ok bool) {
	m := srAlterTableRe.FindStringSubmatch(stripLeadingComments(stmt))
	if m == nil {
		return "", "", false
	}
	first := unquoteSRIdent(m[1])
	second := unquoteSRIdent(m[2])
	if second != "" {
		return first, second, true
	}
	return "", first, first != ""
}

func unquoteSRIdent(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && s[0] == '`' && s[len(s)-1] == '`' {
		s = s[1 : len(s)-1]
	}
	return strings.TrimSpace(s)
}

func quoteSRIdent(s string) string {
	return "`" + strings.ReplaceAll(s, "`", "``") + "`"
}

// srAlterOutcome 根据该表的任务状态决定是否继续等。states 按时间从旧到新。
// 仍有进行中的任务时 wait 为真。最新一条是取消时 cancelled 为真。
func srAlterOutcome(states []string) (wait, cancelled bool) {
	last := ""
	active := ""
	for _, s := range states {
		u := strings.ToUpper(strings.TrimSpace(s))
		if u == "" {
			continue
		}
		last = u
		switch u {
		case "PENDING", "WAITING_TXN", "RUNNING", "FINISHING":
			active = u
		}
	}
	if active != "" {
		return true, false
	}
	if last == "CANCELLED" || last == "CANCELED" {
		return false, true
	}
	return false, false
}

// waitSRSchemaChange 等到该表没有进行中的 schema change。
// 查询 ALTER 不受支持时立刻返回，由调用方按驱动返回时刻记结束时间。
func waitSRSchemaChange(ctx context.Context, poll func(context.Context) ([]string, bool, error), interval time.Duration) error {
	if interval <= 0 {
		interval = srAlterPollInterval
	}
	seenActive := false
	for {
		states, supported, err := poll(ctx)
		if err != nil {
			return err
		}
		if !supported {
			return nil
		}
		wait, cancelled := srAlterOutcome(states)
		if wait {
			seenActive = true
		}
		// 没见过进行中的任务时，列表里的 CANCELLED 是更早的历史任务，不把本条打失败。
		if cancelled && seenActive {
			return fmt.Errorf("StarRocks schema change 已取消")
		}
		if !wait {
			return nil
		}
		select {
		case <-ctx.Done():
			if ctx.Err() == context.DeadlineExceeded {
				return fmt.Errorf("等待 StarRocks schema change 完成超时")
			}
			return ctx.Err()
		case <-time.After(interval):
		}
	}
}

func listSRAlterColumnStates(ctx context.Context, db *sql.DB, targetDB, table string) ([]string, bool, error) {
	if db == nil || strings.TrimSpace(targetDB) == "" || strings.TrimSpace(table) == "" {
		return nil, true, nil
	}
	q := fmt.Sprintf("SHOW ALTER TABLE COLUMN FROM %s", quoteSRIdent(targetDB))
	rows, err := db.QueryContext(ctx, q)
	if err != nil {
		low := strings.ToLower(err.Error())
		if strings.Contains(low, "unknown") || strings.Contains(low, "not supported") || strings.Contains(low, "syntax") {
			return nil, false, nil
		}
		return nil, true, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, true, err
	}
	nameIdx := srColIndex(cols, "TableName")
	if nameIdx < 0 {
		nameIdx = srColIndex(cols, "Table")
	}
	stateIdx := srColIndex(cols, "State")
	jobIdx := srColIndex(cols, "JobId")
	type job struct {
		id    int64
		hasID bool
		state string
		ord   int
	}
	var jobs []job
	ord := 0
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if rows.Scan(ptrs...) != nil {
			continue
		}
		if nameIdx >= 0 && !strings.EqualFold(srCell(vals[nameIdx]), table) {
			continue
		}
		state := ""
		if stateIdx >= 0 {
			state = srCell(vals[stateIdx])
		}
		item := job{state: state, ord: ord}
		ord++
		if jobIdx >= 0 {
			if n, err := strconv.ParseInt(srCell(vals[jobIdx]), 10, 64); err == nil {
				item.id = n
				item.hasID = true
			}
		}
		jobs = append(jobs, item)
	}
	if err := rows.Err(); err != nil {
		return nil, true, err
	}
	sort.SliceStable(jobs, func(i, j int) bool {
		if jobs[i].hasID && jobs[j].hasID && jobs[i].id != jobs[j].id {
			return jobs[i].id < jobs[j].id
		}
		return jobs[i].ord < jobs[j].ord
	})
	out := make([]string, 0, len(jobs))
	for _, j := range jobs {
		out = append(out, j.state)
	}
	return out, true, nil
}

func srColIndex(cols []string, name string) int {
	for i, c := range cols {
		if strings.EqualFold(strings.TrimSpace(c), name) {
			return i
		}
	}
	return -1
}

func srCell(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case []byte:
		return string(t)
	default:
		return fmt.Sprint(t)
	}
}
