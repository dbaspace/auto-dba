package handler

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"auto-dba/internal/sqlcheck"
	"auto-dba/internal/sqlexec"
	"auto-dba/internal/store"
	"auto-dba/internal/ticketexec"
)

func (h *TicketHandler) executeDMLTargets(ctx context.Context, it *store.Issue, targets []dmlTarget) error {
	if it == nil {
		return errors.New("工单不存在")
	}
	if len(targets) == 0 {
		return h.persistExec(it, ticketexec.FailBeforeExec("工单未指定数据库", ticketexec.Record{InstanceID: it.InstanceID, DB: it.DBName}))
	}
	stmtN := len(sqlcheck.SplitSQL(it.SQLContent))
	prev := ticketexec.Parse(it.ExecuteResult)
	merged := &ticketexec.Result{
		StartedAt:      time.Now().UTC().Format(time.RFC3339),
		Success:        true,
		StatementCount: stmtN,
	}
	prog := &store.ExecProgress{Phase: "preparing", Total: len(targets)}
	h.saveProgress(it.ID, prog)
	if err := h.checkpointExec(it, merged); err != nil {
		return err
	}

	var jobs []ddlExecJob
	var skipped []string
	for _, target := range targets {
		if err := ctx.Err(); err != nil {
			return errExecStopped
		}
		inst, err := h.instanceUsableOrRegistered(target.InstanceID, it.TenantID)
		if err != nil {
			return err
		}
		if inst == nil {
			jobs = append(jobs, ddlExecJob{id: target.InstanceID, domain: target.Domain, dbName: target.DBName, failMsg: "实例不存在: " + target.InstanceID})
			continue
		}
		host := ""
		if dial, herr := h.resolveTicketDialHost(inst, target.Domain); herr == nil {
			host = dial
		}
		if ddlDoneSource(prev, target.InstanceID, target.DBName, stmtN) != nil {
			jobs = append(jobs, ddlExecJob{inst: inst, id: target.InstanceID, domain: target.Domain, dbName: target.DBName, host: host, skip: true})
			skipped = append(skipped, inst.Name+"/"+target.DBName)
			continue
		}
		jobs = append(jobs, ddlExecJob{inst: inst, id: target.InstanceID, domain: target.Domain, dbName: target.DBName, host: host})
	}

	doneN, failN, successN := 0, 0, 0
	for _, job := range jobs {
		rec := ticketexec.Record{InstanceID: job.id, DB: job.dbName, Host: job.host}
		if job.inst != nil {
			rec.InstanceName = job.inst.Name
		}
		if job.failMsg != "" {
			rec.ErrorMessage = job.failMsg
			appendCompactDB(merged, rec, false, 0, 1)
			failN++
			doneN++
			continue
		}
		if job.skip {
			rec.SQL = "上次已全部成功，本次跳过"
			appendCompactDB(merged, rec, true, stmtN, 0)
			merged.TargetStats = append(merged.TargetStats, ticketexec.TargetStat{Host: job.host, DB: job.dbName, Success: stmtN})
			successN++
			doneN++
		}
	}
	prog.Phase = "running"
	prog.Total = len(jobs)
	prog.Done = doneN
	prog.Failed = failN
	h.saveProgress(it.ID, prog)
	if err := h.checkpointExec(it, merged); err != nil {
		return err
	}

	live := &ddlLive{prog: prog, merged: merged, doneN: doneN, failN: failN, okN: successN, it: it}
	if err := h.runDMLLanes(ctx, it, jobs, stmtN, live); err != nil {
		return err
	}
	merged.EndedAt = time.Now().UTC().Format(time.RFC3339)
	if note := dmlExecOutcomeSummary(live.okN, live.failN); note != "" {
		merged.Summary = note
		merged.Message = note
	} else if merged.Success && merged.Summary == "" {
		merged.Summary = "DML 已在全部目标执行"
	}
	if len(skipped) > 0 {
		note := "重试跳过此前已全部成功的库：" + strings.Join(skipped, "、")
		if merged.Summary != "" {
			note = merged.Summary + "；" + note
		}
		merged.Summary = note
	}
	return h.persistExec(it, merged)
}

func rememberDMLTargetStat(live *ddlLive, host, db string, success, failed int) {
	if live == nil || live.merged == nil {
		return
	}
	host = strings.TrimSpace(host)
	db = strings.TrimSpace(db)
	live.mu.Lock()
	replaced := false
	for i := range live.merged.TargetStats {
		st := &live.merged.TargetStats[i]
		if strings.TrimSpace(st.Host) == host && strings.EqualFold(strings.TrimSpace(st.DB), db) {
			st.Success = success
			st.Failed = failed
			replaced = true
			break
		}
	}
	if !replaced {
		live.merged.TargetStats = append(live.merged.TargetStats, ticketexec.TargetStat{
			Host: host, DB: db, Success: success, Failed: failed,
		})
	}
	live.mu.Unlock()
}

func dmlExecOutcomeSummary(okN, failN int) string {
	if okN > 0 && failN > 0 {
		return fmt.Sprintf("部分目标执行失败，成功 %d 个库，失败 %d 个库", okN, failN)
	}
	return ""
}

func (h *TicketHandler) runDMLLanes(ctx context.Context, it *store.Issue, jobs []ddlExecJob, stmtN int, live *ddlLive) error {
	localCodes, execs, err := h.executionCatalog()
	if err != nil {
		return err
	}
	lanes := map[string][]ddlExecJob{}
	var order []string
	laneExec := map[string]*sqlexec.Executor{}
	for _, job := range jobs {
		if job.skip || job.failMsg != "" {
			continue
		}
		idc := ""
		if job.inst != nil {
			idc = job.inst.IDC
		}
		dec := sqlexec.Decide(idc, localCodes, execs)
		if dec.Mode == sqlexec.ModeMissing {
			name := job.id
			if job.inst != nil {
				name = job.inst.Name
			}
			h.liveFail(live, ticketexec.Record{
				InstanceID: job.id, InstanceName: name, Host: job.host, DB: job.dbName,
				ErrorMessage: fmt.Sprintf("环境 %s 未绑定执行器，不从本机直连", idc),
			}, 0, 1)
			continue
		}
		key := "local"
		if dec.Mode == sqlexec.ModeRemote {
			key = dec.Executor.ID
			if _, ok := laneExec[key]; !ok {
				cp := *dec.Executor
				laneExec[key] = &cp
			}
		}
		if _, ok := lanes[key]; !ok {
			order = append(order, key)
		}
		lanes[key] = append(lanes[key], job)
	}
	var wg sync.WaitGroup
	var stopErr error
	var once sync.Once
	unhealthy := map[string]string{}
	for _, key := range order {
		if key == "local" {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		ex := laneExec[key]
		if ex == nil {
			unhealthy[key] = "执行器不存在"
			continue
		}
		if err := sqlexec.Probe(ctx, ex.BaseURL, ex.Username, ex.Password); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			unhealthy[key] = err.Error()
		}
	}
	for _, key := range order {
		key := key
		group := lanes[key]
		wg.Add(1)
		go func() {
			defer wg.Done()
			if msg := unhealthy[key]; msg != "" {
				for _, job := range group {
					name := job.id
					if job.inst != nil {
						name = job.inst.Name
					}
					h.liveFail(live, ticketexec.Record{
						InstanceID: job.id, InstanceName: name, Host: job.host, DB: job.dbName,
						ErrorMessage: msg,
					}, 0, 1)
				}
				return
			}
			var runErr error
			if key == "local" {
				runErr = h.runLocalDMLLane(ctx, it, group, stmtN, live)
			} else {
				runErr = h.runRemoteDMLLane(ctx, it, laneExec[key], group, live)
			}
			if runErr != nil {
				once.Do(func() { stopErr = runErr })
			}
		}()
	}
	wg.Wait()
	clearRemoteJobs(it.ID)
	return stopErr
}

func (h *TicketHandler) runLocalDMLLane(ctx context.Context, it *store.Issue, jobs []ddlExecJob, stmtN int, live *ddlLive) error {
	groups := ddlJobsByInstance(jobs)
	var wg sync.WaitGroup
	var once sync.Once
	var stopErr error
	for _, group := range groups {
		group := group
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := h.runLocalDMLInstance(ctx, it, group, stmtN, live); err != nil {
				once.Do(func() { stopErr = err })
			}
		}()
	}
	wg.Wait()
	return stopErr
}

func (h *TicketHandler) runLocalDMLInstance(ctx context.Context, it *store.Issue, jobs []ddlExecJob, stmtN int, live *ddlLive) error {
	for _, job := range jobs {
		if errors.Is(ctx.Err(), context.Canceled) || h.issueStopped(it.ID) {
			return errExecStopped
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		ok, err := h.runOneLocalDML(ctx, it, job, stmtN, live)
		if err != nil {
			return err
		}
		if !ok {
			return nil
		}
	}
	return nil
}

// runOneLocalDML 跑完一个库。失败时 ok 为 false，调用方不再跑这个实例上后面的库。
func (h *TicketHandler) runOneLocalDML(ctx context.Context, it *store.Issue, job ddlExecJob, stmtN int, live *ddlLive) (bool, error) {
	if job.inst == nil {
		h.liveFail(live, ticketexec.Record{
			InstanceID: job.id, DB: job.dbName, Host: job.host, ErrorMessage: "实例不存在: " + job.id,
		}, 0, 1)
		return false, nil
	}
	name := job.inst.Name
	if strings.TrimSpace(name) == "" {
		name = job.id
	}
	check := h.checkTicketSQL(it.SQLContent, it.IssueType, job.inst.DBType, job.id, job.dbName, false, job.domain)
	if !check.OK {
		msg := "执行前审核规则未通过"
		if gate := reviewGateResult(check); gate != nil && strings.TrimSpace(gate.Message) != "" {
			msg = gate.Message
		}
		h.liveFail(live, ticketexec.Record{
			InstanceID: job.id, InstanceName: name, Host: job.host, DB: job.dbName, ErrorMessage: msg,
		}, 0, 1)
		return false, nil
	}
	h.liveTouch(live, job, "", "", 0, stmtN, 0)
	t, err := h.execTarget(job.inst, job.dbName, job.domain)
	if err != nil {
		h.liveFail(live, ticketexec.Record{
			InstanceID: job.id, InstanceName: name, Host: job.host, DB: job.dbName, ErrorMessage: err.Error(),
		}, 0, 1)
		return false, nil
	}
	if job.inst != nil && ticketexec.EngineOf(job.inst.DBType) == "postgres" && h != nil && h.Store != nil {
		t.LockTimeout = h.Store.TicketDMLLockTimeout()
	}
	dbName := job.dbName
	t.OnProgress = func(stmtIndex, stmtTotal int, sessionID int64) {
		h.liveTouch(live, job, "", "", stmtIndex, stmtTotal, sessionID)
	}
	res := ticketexec.Run(ctx, it.IssueType, it.SQLContent, t)
	if errors.Is(ctx.Err(), context.Canceled) || h.issueStopped(it.ID) {
		return false, errExecStopped
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	ok := res != nil && res.Success
	rec := ticketexec.Record{InstanceID: job.id, Host: t.Host, DB: dbName, InstanceName: name}
	successSt, failSt := 0, 0
	if res != nil {
		successSt = res.SuccessCount
		failSt = res.FailCount
		rec.ErrorMessage = res.Message
		for i := range res.Records {
			if strings.TrimSpace(res.Records[i].InstanceID) == "" {
				res.Records[i].InstanceID = job.id
			}
			if strings.TrimSpace(res.Records[i].InstanceName) == "" {
				res.Records[i].InstanceName = name
			}
			if strings.TrimSpace(res.Records[i].DB) == "" {
				res.Records[i].DB = dbName
			}
			if strings.TrimSpace(res.Records[i].Host) == "" {
				res.Records[i].Host = t.Host
			}
		}
	}
	if !ok && rec.ErrorMessage == "" {
		rec.ErrorMessage = "执行失败"
	}
	if res != nil && len(res.Records) > 0 {
		h.liveStatements(live, sqlexec.DBResult{
			InstanceID: job.id, InstanceName: name, Host: t.Host, DB: dbName,
			OK: ok, SuccessCount: successSt, FailCount: failSt, Error: rec.ErrorMessage,
			Records: res.Records,
		})
	} else {
		h.liveRecord(live, rec, ok, successSt, failSt)
	}
	failedSt := failSt
	if !ok && failedSt == 0 {
		failedSt = 1
	}
	rememberDMLTargetStat(live, t.Host, dbName, successSt, failedSt)
	if dmlHaltInstance(ok) {
		return false, nil
	}
	return true, nil
}

func (h *TicketHandler) runRemoteDMLLane(ctx context.Context, it *store.Issue, exec *sqlexec.Executor, jobs []ddlExecJob, live *ddlLive) error {
	if exec == nil {
		return nil
	}
	groups := ddlJobsByInstance(jobs)
	var wg sync.WaitGroup
	var once sync.Once
	var stopErr error
	for _, group := range groups {
		group := group
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := h.runRemoteDMLInstance(ctx, it, exec, group, live); err != nil {
				once.Do(func() { stopErr = err })
			}
		}()
	}
	wg.Wait()
	return stopErr
}

// runRemoteDMLInstance 一个实例一个任务。多个库按顺序各下一个任务，前一个失败就不再下发。
// 不在这里清理远程任务名单，避免把其它实例正在跑的任务清掉。
func (h *TicketHandler) runRemoteDMLInstance(ctx context.Context, it *store.Issue, exec *sqlexec.Executor, jobs []ddlExecJob, live *ddlLive) error {
	for _, job := range jobs {
		if errors.Is(ctx.Err(), context.Canceled) || h.issueStopped(it.ID) {
			return errExecStopped
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		ok, err := h.runOneRemoteDML(ctx, it, exec, job, live)
		if err != nil {
			return err
		}
		if !ok {
			return nil
		}
	}
	return nil
}

func (h *TicketHandler) runOneRemoteDML(ctx context.Context, it *store.Issue, exec *sqlexec.Executor, job ddlExecJob, live *ddlLive) (bool, error) {
	name := job.id
	env := ""
	dbType := ""
	if job.inst != nil {
		name = job.inst.Name
		env = job.inst.IDC
		dbType = job.inst.DBType
	}
	check := h.checkTicketSQL(it.SQLContent, it.IssueType, dbType, job.id, job.dbName, false, job.domain)
	if !check.OK {
		msg := "执行前审核规则未通过"
		if gate := reviewGateResult(check); gate != nil && strings.TrimSpace(gate.Message) != "" {
			msg = gate.Message
		}
		h.liveFail(live, ticketexec.Record{
			InstanceID: job.id, InstanceName: name, Host: job.host, DB: job.dbName, ErrorMessage: msg,
		}, 0, 1)
		return false, nil
	}
	t, err := h.execTarget(job.inst, job.dbName, job.domain)
	if err != nil {
		h.liveFail(live, ticketexec.Record{
			InstanceID: job.id, InstanceName: name, Host: job.host, DB: job.dbName, ErrorMessage: err.Error(),
		}, 0, 1)
		return false, nil
	}
	target := sqlexec.Target{
		InstanceID: job.id, InstanceName: name, Host: t.Host, Port: t.Port,
		Username: t.Username, Password: t.Password, DBName: job.dbName, DBType: t.DBType, Env: env,
	}
	if ticketexec.EngineOf(dbType) == "postgres" && h != nil && h.Store != nil {
		target.LockTimeoutMS = h.Store.TicketDMLLockTimeout().Milliseconds()
	}
	jobID, err := sqlexec.Submit(ctx, exec.BaseURL, exec.Username, exec.Password, sqlexec.JobRequest{
		IssueType: it.IssueType, SQL: it.SQLContent, Targets: []sqlexec.Target{target},
	})
	if err != nil {
		h.liveFail(live, ticketexec.Record{
			InstanceID: job.id, InstanceName: name, Host: t.Host, DB: job.dbName,
			ErrorMessage: "下发执行器失败: " + err.Error(),
		}, 0, 1)
		return false, nil
	}
	trackRemoteJob(it.ID, remoteHandle{
		BaseURL: exec.BaseURL, Username: exec.Username, Password: exec.Password,
		JobID: jobID, InstanceID: job.id,
	})
	stopThis := func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		_ = sqlexec.StopJob(stopCtx, exec.BaseURL, exec.Username, exec.Password, jobID)
		cancel()
	}
	var applied int
	miss := 0
	for {
		if errors.Is(ctx.Err(), context.Canceled) || h.issueStopped(it.ID) {
			stopThis()
			return false, errExecStopped
		}
		if err := ctx.Err(); err != nil {
			return false, err
		}
		view, err := sqlexec.Get(ctx, exec.BaseURL, exec.Username, exec.Password, jobID, applied)
		if err != nil {
			if errors.Is(ctx.Err(), context.Canceled) || h.issueStopped(it.ID) {
				stopThis()
				return false, errExecStopped
			}
			miss++
			if miss < 5 {
				select {
				case <-ctx.Done():
				case <-time.After(2 * time.Second):
				}
				continue
			}
			h.liveFail(live, ticketexec.Record{
				InstanceID: job.id, InstanceName: name, Host: t.Host, DB: job.dbName,
				ErrorMessage: "读取执行器进度失败: " + err.Error(),
			}, 0, 1)
			return false, nil
		}
		miss = 0
		h.liveRemoteProgress(live, exec.Name, env, view)
		fresh := view.Results
		if !view.Incremental && applied < len(view.Results) {
			fresh = view.Results[applied:]
		}
		if view.Incremental || applied < len(view.Results) {
			for _, item := range fresh {
				h.applyRemoteDB(live, item)
			}
			if view.Incremental {
				applied += len(fresh)
			} else {
				applied = len(view.Results)
			}
		}
		if view.Status == sqlexec.JobStopped {
			return false, errExecStopped
		}
		if view.Status != sqlexec.JobRunning {
			ok := len(view.Results) > 0 && view.Results[len(view.Results)-1].OK
			if len(view.Results) > 0 {
				last := view.Results[len(view.Results)-1]
				failedN := last.FailCount
				if !ok && failedN == 0 {
					failedN = 1
				}
				rememberDMLTargetStat(live, t.Host, job.dbName, last.SuccessCount, failedN)
			}
			return ok, nil
		}
		select {
		case <-ctx.Done():
		case <-time.After(2 * time.Second):
		}
	}
}
