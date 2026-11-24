package ticketexec

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	srAlterPollInterval = 2 * time.Second
	// 连续这么多次都没有更大的 JobId，就当作这次语句没有异步改表任务。
	srAlterMissLimit = 3
)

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

// srAlterJob 是 SHOW ALTER TABLE COLUMN 里属于目标表的一条任务。
type srAlterJob struct {
	ID     int64
	State  string
	Create time.Time
	Finish time.Time
}

func maxSRAlterJobID(jobs []srAlterJob) int64 {
	var max int64
	for _, job := range jobs {
		if job.ID > max {
			max = job.ID
		}
	}
	return max
}

func srAlterActive(state string) bool {
	switch strings.ToUpper(strings.TrimSpace(state)) {
	case "PENDING", "WAITING_TXN", "RUNNING", "FINISHING":
		return true
	default:
		return false
	}
}

func srAlterCancelled(state string) bool {
	switch strings.ToUpper(strings.TrimSpace(state)) {
	case "CANCELLED", "CANCELED":
		return true
	default:
		return false
	}
}

// newestSRAlterJob 取 JobId 大于 baseline 的那一条。没有时 ok 为假，旧的 FINISHED 不算本次任务。
func newestSRAlterJob(jobs []srAlterJob, baseline int64) (srAlterJob, bool) {
	var best srAlterJob
	ok := false
	for _, job := range jobs {
		if job.ID <= baseline {
			continue
		}
		if !ok || job.ID > best.ID {
			best = job
			ok = true
		}
	}
	return best, ok
}

// applySRAlterTimes 有 CreateTime 和 FinishTime 时用工单起止替换驱动返回时刻。
func applySRAlterTimes(started, driverEnd, create, finish time.Time, found bool, now time.Time) (time.Time, time.Time) {
	if !found {
		return started, driverEnd
	}
	if !create.IsZero() && !finish.IsZero() && !finish.Before(create) {
		return create, finish
	}
	if now.IsZero() {
		now = time.Now()
	}
	return started, now
}

// waitSRAlterJob 等到本次新建的 schema change 结束。
// found 为假表示没有更大的 JobId，或 SHOW ALTER 不受支持，调用方保持驱动返回时刻。
func waitSRAlterJob(ctx context.Context, baseline int64, poll func(context.Context) ([]srAlterJob, bool, error), interval time.Duration) (create, finish time.Time, found bool, err error) {
	if interval <= 0 {
		interval = srAlterPollInterval
	}
	miss := 0
	for {
		jobs, supported, pollErr := poll(ctx)
		if pollErr != nil {
			return time.Time{}, time.Time{}, false, pollErr
		}
		if !supported {
			return time.Time{}, time.Time{}, false, nil
		}
		job, ok := newestSRAlterJob(jobs, baseline)
		if !ok {
			miss++
			if miss >= srAlterMissLimit {
				return time.Time{}, time.Time{}, false, nil
			}
		} else if srAlterActive(job.State) {
			miss = 0
		} else if srAlterCancelled(job.State) {
			return time.Time{}, time.Time{}, false, fmt.Errorf("StarRocks schema change 已取消")
		} else {
			return job.Create, job.Finish, true, nil
		}
		select {
		case <-ctx.Done():
			if ctx.Err() == context.DeadlineExceeded {
				return time.Time{}, time.Time{}, false, fmt.Errorf("等待 StarRocks schema change 完成超时")
			}
			return time.Time{}, time.Time{}, false, ctx.Err()
		case <-time.After(interval):
		}
	}
}

func listSRAlterJobs(ctx context.Context, db *sql.DB, targetDB, table string) ([]srAlterJob, bool, error) {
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
	createIdx := srColIndex(cols, "CreateTime")
	finishIdx := srColIndex(cols, "FinishTime")
	var jobs []srAlterJob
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
		item := srAlterJob{}
		if stateIdx >= 0 {
			item.State = srCell(vals[stateIdx])
		}
		if jobIdx >= 0 {
			if n, err := strconv.ParseInt(strings.TrimSpace(srCell(vals[jobIdx])), 10, 64); err == nil {
				item.ID = n
			}
		}
		if createIdx >= 0 {
			item.Create = srTimeCell(vals[createIdx])
		}
		if finishIdx >= 0 {
			item.Finish = srTimeCell(vals[finishIdx])
		}
		jobs = append(jobs, item)
	}
	if err := rows.Err(); err != nil {
		return nil, true, err
	}
	return jobs, true, nil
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
	case time.Time:
		return t.UTC().Format("2006-01-02 15:04:05")
	default:
		return fmt.Sprint(t)
	}
}

func srTimeCell(v any) time.Time {
	switch t := v.(type) {
	case time.Time:
		if t.IsZero() {
			return time.Time{}
		}
		return t.UTC()
	case *time.Time:
		if t == nil || t.IsZero() {
			return time.Time{}
		}
		return t.UTC()
	default:
		return parseSRAlterTime(srCell(v))
	}
}

func parseSRAlterTime(s string) time.Time {
	s = strings.TrimSpace(s)
	if s == "" || strings.EqualFold(s, "null") || strings.HasPrefix(s, "0000-00-00") {
		return time.Time{}
	}
	for _, layout := range []string{
		"2006-01-02 15:04:05",
		"2006-01-02 15:04:05.000",
		"2006-01-02 15:04:05.000000",
		time.RFC3339,
		time.RFC3339Nano,
	} {
		if t, err := time.ParseInLocation(layout, s, time.UTC); err == nil {
			return t
		}
	}
	return time.Time{}
}
