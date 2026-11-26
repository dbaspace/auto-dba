package handler

import (
	"context"
	"fmt"
	"strings"
	"time"

	"auto-dba/internal/sqlcheck"
	"auto-dba/internal/sqlexec"
	"auto-dba/internal/store"
	"auto-dba/internal/ticketexec"
)

// dmlTableProbeForCheck 仅测试注入。生产为 nil，改为按执行路径 EXPLAIN。
var dmlTableProbeForCheck func(sqlContent, instanceID, dbName, dialDomain, engine string) ([]ticketexec.ExplainHit, error)

// confirmDMLTables 对每条 DML 做 EXPLAIN。静态规则是否通过不影响后续语句。
func (h *TicketHandler) confirmDMLTables(res sqlcheck.Result, sqlContent, instanceID, dbName, dialDomain, engine string) sqlcheck.Result {
	var (
		hits []ticketexec.ExplainHit
		err  error
	)
	if dmlTableProbeForCheck != nil {
		hits, err = dmlTableProbeForCheck(sqlContent, instanceID, dbName, dialDomain, engine)
	} else {
		hits, err = h.probeDMLTables(sqlContent, instanceID, dbName, dialDomain)
	}
	if err != nil {
		return failTableProbe(res, sqlContent, explainBlockMessage(err))
	}
	return mergeMissingRelations(res, hits)
}

// mergeMissingRelations 把缺表写回该语句原有的检测行。缺列等其它错误不改这一行。
func mergeMissingRelations(res sqlcheck.Result, hits []ticketexec.ExplainHit) sqlcheck.Result {
	used := make([]bool, len(res.Statements))
	var prev []string
	for _, hit := range hits {
		if hit.ErrText != "" && ticketexec.IsMissingRelation(hit.ErrText) && !ticketexec.RelationCreatedEarlier(prev, hit.ErrText) {
			res.OK = false
			if i := matchStatementRow(res.Statements, used, hit.SQL); i >= 0 {
				used[i] = true
				appendMissingRelation(&res.Statements[i], hit.ErrText)
			}
		}
		if strings.TrimSpace(hit.SQL) != "" {
			prev = append(prev, hit.SQL)
		}
	}
	return res
}

// appendMissingRelation 把缺表写进这一行。已有静态错误时两条都留下。
func appendMissingRelation(row *sqlcheck.StatementRow, explainErr string) {
	if row == nil {
		return
	}
	explainErr = strings.TrimSpace(explainErr)
	if explainErr == "" {
		return
	}
	if strings.EqualFold(row.ErrorLevel, "ERROR") && strings.TrimSpace(row.Message) != "" && row.Message != "通过" {
		if !strings.Contains(row.Message, explainErr) {
			row.Message = row.Message + "\n" + explainErr
		}
		return
	}
	row.Stage = "explain"
	row.ErrorLevel = "ERROR"
	row.Message = explainErr
	row.RuleID = ""
}

func matchStatementRow(rows []sqlcheck.StatementRow, used []bool, sqlText string) int {
	for i := range rows {
		if i < len(used) && used[i] {
			continue
		}
		if sameCheckSQL(rows[i].SQL, sqlText) {
			return i
		}
	}
	return -1
}

func sameCheckSQL(a, b string) bool {
	return normalizeCheckSQL(a) == normalizeCheckSQL(b)
}

func normalizeCheckSQL(s string) string {
	s = strings.TrimSpace(s)
	for strings.HasSuffix(s, ";") {
		s = strings.TrimSpace(strings.TrimSuffix(s, ";"))
	}
	return strings.Join(strings.Fields(s), " ")
}

func explainBlockMessage(err error) string {
	msg := strings.TrimSpace(err.Error())
	if strings.Contains(msg, "无法确认表是否存在") {
		return msg
	}
	return "无法连接目标库，无法确认表是否存在：" + msg
}

func failTableProbe(res sqlcheck.Result, sqlText, msg string) sqlcheck.Result {
	res.OK = false
	res.Statements = append(res.Statements, sqlcheck.StatementRow{
		Stage:      "explain",
		ErrorLevel: "ERROR",
		Message:    msg,
		SQL:        sqlText,
	})
	return res
}

func (h *TicketHandler) probeDMLTables(sqlContent, instanceID, dbName, dialDomain string) ([]ticketexec.ExplainHit, error) {
	if h == nil || h.Store == nil {
		return nil, fmt.Errorf("无法确认表是否存在")
	}
	inst, err := h.Store.GetInstance(instanceID)
	if err != nil || inst == nil {
		return nil, fmt.Errorf("无法确认表是否存在：实例不存在")
	}
	localCodes, execs, routeErr := h.executionCatalog()
	if routeErr != nil {
		return nil, fmt.Errorf("无法确认表是否存在：%s", routeErr.Error())
	}
	dec := sqlexec.Decide(inst.IDC, localCodes, execs)
	if dec.Mode == sqlexec.ModeMissing {
		return nil, fmt.Errorf("环境 %s 未绑定执行器，无法确认表是否存在", inst.IDC)
	}
	target, err := h.execTarget(inst, dbName, dialDomain)
	if err != nil {
		return nil, err
	}
	stmts := sqlcheck.SplitSQL(sqlContent)
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	if dec.Mode == sqlexec.ModeRemote {
		return probeExplainRemote(ctx, inst, target, dec.Executor, stmts)
	}
	return ticketexec.ProbeExplain(ctx, target, stmts)
}

func probeExplainRemote(ctx context.Context, inst *store.Instance, t ticketexec.Target, exec *sqlexec.Executor, stmts []string) ([]ticketexec.ExplainHit, error) {
	if exec == nil {
		return nil, fmt.Errorf("未绑定执行器，无法确认表是否存在")
	}
	stmts = filterExplainStmts(stmts)
	if len(stmts) == 0 {
		return nil, nil
	}
	remote := sqlexec.Target{
		InstanceID: inst.ID, InstanceName: inst.Name, Host: t.Host, Port: t.Port,
		Username: t.Username, Password: t.Password, DBName: t.DBName, DBType: t.DBType, Env: inst.IDC,
	}
	var hits []ticketexec.ExplainHit
	rest := stmts
	for len(rest) > 0 {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("连接失败: %w", err)
		}
		jobID, err := sqlexec.Submit(ctx, exec.BaseURL, exec.Username, exec.Password, sqlexec.JobRequest{
			IssueType: store.IssueTypeDML,
			SQL:       joinExplain(rest),
			Targets:   []sqlexec.Target{remote},
		})
		if err != nil {
			return nil, err
		}
		view, err := pollExplainJob(ctx, exec, jobID)
		if err != nil {
			return nil, err
		}
		if len(view.Results) == 0 {
			return nil, fmt.Errorf("执行器没有返回 EXPLAIN 结果")
		}
		item := view.Results[len(view.Results)-1]
		if item.OK {
			for _, stmt := range rest {
				hits = append(hits, ticketexec.ExplainHit{SQL: stmt})
			}
			return hits, nil
		}
		okN, failText, setup := explainJobProgress(item)
		if setup || isConnectText(failText) || isConnectText(item.Error) {
			msg := failText
			if msg == "" {
				msg = item.Error
			}
			if msg == "" {
				msg = "连接失败"
			}
			return nil, fmt.Errorf("%s", msg)
		}
		if okN > len(rest) {
			okN = len(rest)
		}
		for i := 0; i < okN; i++ {
			hits = append(hits, ticketexec.ExplainHit{SQL: rest[i]})
		}
		failedSQL := ""
		if okN < len(rest) {
			failedSQL = rest[okN]
		}
		if failText == "" {
			failText = item.Error
		}
		hits = append(hits, ticketexec.ExplainHit{SQL: failedSQL, ErrText: failText})
		if okN >= len(rest) {
			return hits, nil
		}
		rest = rest[okN+1:]
	}
	return hits, nil
}

func filterExplainStmts(stmts []string) []string {
	out := make([]string, 0, len(stmts))
	for _, stmt := range stmts {
		if ticketexec.ExplainSQL(stmt) != "" {
			out = append(out, stmt)
		}
	}
	return out
}

func joinExplain(stmts []string) string {
	parts := make([]string, 0, len(stmts))
	for _, stmt := range stmts {
		q := ticketexec.ExplainSQL(stmt)
		if q == "" {
			continue
		}
		parts = append(parts, q)
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, ";\n") + ";"
}

func pollExplainJob(ctx context.Context, exec *sqlexec.Executor, jobID string) (sqlexec.JobView, error) {
	miss := 0
	for {
		if err := ctx.Err(); err != nil {
			stopCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = sqlexec.StopJob(stopCtx, exec.BaseURL, exec.Username, exec.Password, jobID)
			cancel()
			return sqlexec.JobView{}, fmt.Errorf("连接失败: %w", err)
		}
		view, err := sqlexec.Get(ctx, exec.BaseURL, exec.Username, exec.Password, jobID, 0)
		if err != nil {
			miss++
			if miss >= remoteGetFailLimit || ctx.Err() != nil {
				return sqlexec.JobView{}, err
			}
		} else if view.Status == sqlexec.JobStopped {
			return sqlexec.JobView{}, fmt.Errorf("执行器已停止 EXPLAIN")
		} else if view.Status != sqlexec.JobRunning {
			return view, nil
		}
		select {
		case <-ctx.Done():
		case <-time.After(400 * time.Millisecond):
		}
	}
}

func explainJobProgress(item sqlexec.DBResult) (okN int, failText string, setup bool) {
	if len(item.Records) == 0 {
		return 0, item.Error, isConnectText(item.Error)
	}
	for _, rec := range item.Records {
		sqlText := strings.TrimSpace(rec.SQL)
		if sqlText == "(连接)" || sqlText == "(BEGIN)" || sqlText == "(SET lock_timeout)" || sqlText == "(过滤)" || sqlText == ticketexec.PrecheckSQL {
			if rec.Status == "failed" {
				msg := rec.ErrorMessage
				if msg == "" {
					msg = item.Error
				}
				return 0, msg, true
			}
			continue
		}
		if rec.Status == "failed" {
			msg := rec.ErrorMessage
			if msg == "" {
				msg = item.Error
			}
			return okN, msg, false
		}
		if rec.Status == "success" {
			okN++
		}
	}
	if !item.OK {
		return okN, item.Error, isConnectText(item.Error)
	}
	return okN, "", false
}

func isConnectText(msg string) bool {
	m := strings.ToLower(msg)
	return strings.Contains(msg, "连接失败") || strings.Contains(msg, "地址不通") || strings.Contains(m, "connection refused") || strings.Contains(m, "i/o timeout")
}
