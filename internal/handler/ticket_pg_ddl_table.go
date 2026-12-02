package handler

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"auto-dba/internal/sqlcheck"
	"auto-dba/internal/sqlexec"
	"auto-dba/internal/store"
	"auto-dba/internal/ticketexec"
)

// confirmPostgresDDLTables 在静态规则之后，用一条目录查询确认 PostgreSQL 要改的表是否存在。
func (h *TicketHandler) confirmPostgresDDLTables(ctx context.Context, res sqlcheck.Result, issueType, dbType, sqlContent, dbName, instanceID string, skip bool, sources []ddlCheckSource) sqlcheck.Result {
	if skip || res.ConstraintCheckSkipped || !strings.EqualFold(strings.TrimSpace(issueType), store.IssueTypeDDL) {
		return res
	}
	if h.resolveReviewEngine(dbType, instanceID) != "postgres" {
		return res
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return res
	}
	tables := sqlcheck.PostgresDDLObjects(sqlContent)
	if len(tables) == 0 {
		return res
	}
	sources = uniqueDDLSources(sources)
	if len(sources) == 0 {
		return appendCheckError(res, "无法确认表是否存在", sqlContent)
	}
	type one struct {
		msgs []string
	}
	out := make([]one, len(sources))
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i, src := range sources {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, src ddlCheckSource) {
			defer wg.Done()
			defer func() { <-sem }()
			out[i].msgs = h.pgDDLSourceMessages(ctx, src, dbName, tables)
		}(i, src)
	}
	wg.Wait()
	for _, item := range out {
		for _, msg := range item.msgs {
			res = appendCheckError(res, msg, sqlContent)
		}
	}
	return res
}

func (h *TicketHandler) pgDDLSourceMessages(ctx context.Context, src ddlCheckSource, dbName string, tables []sqlcheck.DDLObject) []string {
	label := h.ddlSourceLabel(src.InstanceID, src.Domain, dbName)
	missing, err := h.probePostgresTables(ctx, src.InstanceID, dbName, src.Domain, tables)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return []string{explainBlockMessage(err) + "：" + label}
	}
	var msgs []string
	for _, table := range missing {
		table = strings.TrimSpace(table)
		if table == "" {
			continue
		}
		msgs = append(msgs, label+"不存在表 "+table)
	}
	return msgs
}

func (h *TicketHandler) probePostgresTables(ctx context.Context, instanceID, dbName, domain string, tables []sqlcheck.DDLObject) ([]string, error) {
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
	target, err := h.execTarget(inst, dbName, domain)
	if err != nil {
		return nil, err
	}
	cctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	if dec.Mode == sqlexec.ModeRemote {
		return probePostgresTablesRemote(cctx, inst, target, dec.Executor, tables)
	}
	return ticketexec.ProbePostgresRelations(cctx, target, tables)
}

func probePostgresTablesRemote(ctx context.Context, inst *store.Instance, t ticketexec.Target, exec *sqlexec.Executor, tables []sqlcheck.DDLObject) ([]string, error) {
	if exec == nil {
		return nil, fmt.Errorf("未绑定执行器，无法确认表是否存在")
	}
	sqlText := ticketexec.PostgresMissingRelationSQL(tables)
	if sqlText == "" {
		return nil, nil
	}
	remote := sqlexec.Target{
		InstanceID: inst.ID, InstanceName: inst.Name, Host: t.Host, Port: t.Port,
		Username: t.Username, Password: t.Password, DBName: t.DBName, DBType: t.DBType, Env: inst.IDC,
	}
	jobID, err := sqlexec.Submit(ctx, exec.BaseURL, exec.Username, exec.Password, sqlexec.JobRequest{
		IssueType: store.IssueTypeDML,
		SQL:       sqlText,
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
		return nil, fmt.Errorf("执行器没有返回表核对结果")
	}
	item := view.Results[len(view.Results)-1]
	if item.OK {
		return nil, nil
	}
	_, failText, setup := explainJobProgress(item)
	if failText == "" {
		failText = item.Error
	}
	if setup || isConnectText(failText) {
		if failText == "" {
			failText = "连接失败"
		}
		return nil, fmt.Errorf("%s", failText)
	}
	const mark = "missing_relation:"
	if i := strings.Index(strings.ToLower(failText), mark); i >= 0 {
		raw := strings.TrimSpace(failText[i+len(mark):])
		raw = strings.Trim(raw, ` "'`)
		var missing []string
		for _, part := range strings.Split(raw, ",") {
			part = strings.TrimSpace(part)
			if part != "" {
				missing = append(missing, part)
			}
		}
		if len(missing) > 0 {
			return missing, nil
		}
	}
	if failText == "" {
		failText = "无法确认表是否存在"
	}
	return nil, fmt.Errorf("%s", failText)
}
