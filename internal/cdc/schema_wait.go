package cdc

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

func WaitSRAlterColumn(ctx context.Context, db *sql.DB, targetDB, table string, timeout time.Duration) error {
	if db == nil || strings.TrimSpace(table) == "" {
		return nil
	}
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	deadline := time.Now().Add(timeout)
	for {
		state, err := latestSRAlterColumnState(ctx, db, targetDB, table)
		if err != nil {
			return err
		}
		switch strings.ToUpper(strings.TrimSpace(state)) {
		case "", "FINISHED", "CANCELLED", "CANCELED":
			if strings.EqualFold(state, "CANCELLED") || strings.EqualFold(state, "CANCELED") {
				return fmt.Errorf("StarRocks schema change cancelled for %s", table)
			}
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("等待 %s schema change 超时（state=%s）", table, state)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

// SRAlterWaitTimeout 加列后等待 StarRocks schema change 完成的最长时间。
const SRAlterWaitTimeout = 10 * time.Minute

// WaitSRAlterReady 等到该表没有进行中的 schema change，且 cols 全部出现在表结构里。
// 快速 schema 演进没有 ALTER 记录、列立即可见，也算完成。任务被取消或超时返回错误。
func WaitSRAlterReady(ctx context.Context, db *sql.DB, targetDB, table string, cols []string, timeout time.Duration) error {
	if db == nil || strings.TrimSpace(table) == "" {
		return nil
	}
	return waitSRAlterReady(ctx,
		func() ([]string, bool, error) { return listSRAlterJobStates(ctx, db, targetDB, table) },
		func() ([]string, error) { return ListSRColumns(ctx, db, targetDB, table) },
		table, cols, timeout, 3*time.Second)
}

func waitSRAlterReady(ctx context.Context, jobs func() ([]string, bool, error), columns func() ([]string, error), table string, want []string, timeout, interval time.Duration) error {
	if timeout <= 0 {
		timeout = SRAlterWaitTimeout
	}
	deadline := time.Now().Add(timeout)
	for {
		states, _, jerr := jobs()
		have, cerr := columns()
		missing := missingColumns(want, have)
		active, last := "", ""
		for _, s := range states {
			u := strings.ToUpper(strings.TrimSpace(s))
			last = u
			switch u {
			case "PENDING", "WAITING_TXN", "RUNNING", "FINISHING":
				active = u
			}
		}
		if cerr == nil && active == "" && len(missing) == 0 {
			return nil
		}
		if active == "" && cerr == nil && len(missing) > 0 && (last == "CANCELLED" || last == "CANCELED") {
			return fmt.Errorf("StarRocks 表 %s 的加列任务已被取消，缺少列：%s", table, strings.Join(missing, ", "))
		}
		if time.Now().After(deadline) {
			state := active
			if state == "" {
				state = last
			}
			msg := fmt.Sprintf("等待 %s 加列完成超时（%s，state=%s", table, timeout, defaultStr(state, "-"))
			if len(missing) > 0 {
				msg += "，缺少列：" + strings.Join(missing, ", ")
			}
			if jerr != nil {
				msg += "，查询 ALTER 状态失败：" + jerr.Error()
			}
			if cerr != nil {
				msg += "，读取表结构失败：" + cerr.Error()
			}
			return fmt.Errorf("%s）", msg)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("等待 %s 加列完成被中断：%w", table, ctx.Err())
		case <-time.After(interval):
		}
	}
}

func missingColumns(want, have []string) []string {
	set := map[string]struct{}{}
	for _, h := range have {
		set[strings.ToLower(strings.TrimSpace(h))] = struct{}{}
	}
	var out []string
	for _, w := range want {
		w = strings.TrimSpace(w)
		if w == "" {
			continue
		}
		if _, ok := set[strings.ToLower(w)]; !ok {
			out = append(out, w)
		}
	}
	return out
}

// listSRAlterJobStates 按出现顺序返回该表全部列变更任务的状态；不支持 SHOW ALTER 时 supported=false。
func listSRAlterJobStates(ctx context.Context, db *sql.DB, targetDB, table string) ([]string, bool, error) {
	rows, err := db.QueryContext(ctx, fmt.Sprintf("SHOW ALTER TABLE COLUMN FROM `%s`", targetDB))
	if err != nil {
		low := strings.ToLower(err.Error())
		if strings.Contains(low, "unknown") || strings.Contains(low, "not supported") || strings.Contains(low, "syntax") {
			return nil, false, nil
		}
		return nil, true, err
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	nameIdx := indexFold(cols, "TableName")
	if nameIdx < 0 {
		nameIdx = indexFold(cols, "Table")
	}
	stateIdx := indexFold(cols, "State")
	var out []string
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if rows.Scan(ptrs...) != nil {
			continue
		}
		if nameIdx >= 0 && !strings.EqualFold(asString(vals[nameIdx]), table) {
			continue
		}
		if stateIdx >= 0 {
			out = append(out, asString(vals[stateIdx]))
		}
	}
	return out, true, rows.Err()
}

func latestSRAlterColumnState(ctx context.Context, db *sql.DB, targetDB, table string) (string, error) {
	stmts := []string{
		fmt.Sprintf("SHOW ALTER TABLE COLUMN FROM `%s`", targetDB),
		"SHOW ALTER TABLE COLUMN",
	}
	var last error
	for _, stmt := range stmts {
		rows, err := db.QueryContext(ctx, stmt)
		if err != nil {
			last = err
			continue
		}
		cols, _ := rows.Columns()
		nameIdx := indexFold(cols, "TableName")
		if nameIdx < 0 {
			nameIdx = indexFold(cols, "Table")
		}
		stateIdx := indexFold(cols, "State")
		state := ""
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if rows.Scan(ptrs...) != nil {
				continue
			}
			if nameIdx >= 0 && !strings.EqualFold(asString(vals[nameIdx]), table) {
				continue
			}
			if stateIdx >= 0 {
				state = asString(vals[stateIdx])
			}
		}
		rows.Close()
		return state, nil
	}
	if last != nil && (strings.Contains(strings.ToLower(last.Error()), "unknown") || strings.Contains(strings.ToLower(last.Error()), "not supported")) {
		return "", nil
	}
	return "", last
}
