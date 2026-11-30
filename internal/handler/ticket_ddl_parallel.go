package handler

import (
	"strings"
	"sync"

	"auto-dba/internal/store"
	"auto-dba/internal/ticketexec"
)

// ddlJobsByInstance 把一次执行里要跑的库按实例分组。组内保持原顺序。
// 跳过和执行前已失败的库不进入分组。
func ddlJobsByInstance(jobs []ddlExecJob) [][]ddlExecJob {
	var order []string
	groups := map[string][]ddlExecJob{}
	for _, job := range jobs {
		if job.skip || job.failMsg != "" {
			continue
		}
		id := strings.TrimSpace(job.id)
		if _, ok := groups[id]; !ok {
			order = append(order, id)
		}
		groups[id] = append(groups[id], job)
	}
	out := make([][]ddlExecJob, 0, len(order))
	for _, id := range order {
		out = append(out, groups[id])
	}
	return out
}

func ddlExecutableInstanceIDs(jobs []ddlExecJob) []string {
	seen := map[string]struct{}{}
	var out []string
	for _, job := range jobs {
		if job.skip || job.failMsg != "" {
			continue
		}
		id := strings.TrimSpace(job.id)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

func ddlJobsAfter(jobs []ddlExecJob, applied int) []ddlExecJob {
	if applied <= 0 {
		return jobs
	}
	if applied >= len(jobs) {
		return nil
	}
	return jobs[applied:]
}

func ddlTerminatedRecord(job ddlExecJob) ticketexec.Record {
	name := strings.TrimSpace(job.id)
	if job.inst != nil && strings.TrimSpace(job.inst.Name) != "" {
		name = strings.TrimSpace(job.inst.Name)
	}
	return ticketexec.Record{
		InstanceID:   job.id,
		InstanceName: name,
		Host:         job.host,
		DB:           job.dbName,
		ErrorMessage: "执行已终止",
	}
}

type ddlInstPhase int

const (
	ddlInstPending ddlInstPhase = iota
	ddlInstRunning
	ddlInstDone
	ddlInstHalted
)

// ddlSession 是本机某个实例当前库的会话，供只终止该实例时杀掉。
type ddlSession struct {
	InstanceID string
	Host       string
	DB         string
	Engine     string
	SessionID  int64
}

type ddlRun struct {
	mu         sync.Mutex
	phases     map[string]ddlInstPhase
	sessions   map[string]ddlSession
	ticketStop bool
}

var ddlRuns sync.Map

func beginDDLRun(issueID string, instanceIDs []string) *ddlRun {
	run := &ddlRun{
		phases:   map[string]ddlInstPhase{},
		sessions: map[string]ddlSession{},
	}
	for _, id := range instanceIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, ok := run.phases[id]; ok {
			continue
		}
		run.phases[id] = ddlInstPending
	}
	issueID = strings.TrimSpace(issueID)
	if issueID != "" {
		ddlRuns.Store(issueID, run)
	}
	return run
}

func endDDLRun(issueID string) {
	ddlRuns.Delete(strings.TrimSpace(issueID))
}

func ddlRunOf(issueID string) *ddlRun {
	v, ok := ddlRuns.Load(strings.TrimSpace(issueID))
	if !ok {
		return nil
	}
	run, _ := v.(*ddlRun)
	return run
}

func (r *ddlRun) halted(id string) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.phases[strings.TrimSpace(id)] == ddlInstHalted
}

// startInstance 把实例标成执行中。已经终止或完成时返回 false，不覆盖终止标记。
func (r *ddlRun) startInstance(id string) bool {
	if r == nil {
		return true
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	id = strings.TrimSpace(id)
	switch r.phases[id] {
	case ddlInstHalted, ddlInstDone:
		return false
	default:
		r.phases[id] = ddlInstRunning
		return true
	}
}

func (r *ddlRun) finishInstance(id string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	id = strings.TrimSpace(id)
	if r.phases[id] == ddlInstHalted {
		return
	}
	r.phases[id] = ddlInstDone
}

// halt 把选中且尚未完成的实例标成终止。还有实例未结束时返回 true。
func (r *ddlRun) halt(ids []string) (remaining bool) {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		ph, ok := r.phases[id]
		if !ok || ph == ddlInstDone {
			continue
		}
		r.phases[id] = ddlInstHalted
	}
	for _, ph := range r.phases {
		if ph == ddlInstPending || ph == ddlInstRunning {
			return true
		}
	}
	r.ticketStop = true
	return false
}

func (r *ddlRun) ticketStopped() bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ticketStop
}

func (r *ddlRun) noteSession(id string, s ddlSession) {
	if r == nil || s.SessionID <= 0 {
		return
	}
	r.mu.Lock()
	r.sessions[strings.TrimSpace(id)] = s
	r.mu.Unlock()
}

func (r *ddlRun) clearSession(id string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	delete(r.sessions, strings.TrimSpace(id))
	r.mu.Unlock()
}

func (r *ddlRun) sessionsOf(ids []string) []ddlSession {
	if r == nil {
		return nil
	}
	want := map[string]struct{}{}
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id != "" {
			want[id] = struct{}{}
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []ddlSession
	for id, s := range r.sessions {
		if _, ok := want[id]; ok && s.SessionID > 0 {
			out = append(out, s)
		}
	}
	return out
}

// ddlStopByInstance 多实例 DDL 才按勾选实例终止。单实例 DDL、DML 和其它工单一次终止整单。
func ddlStopByInstance(it *store.Issue) bool {
	if it == nil || it.IssueType != store.IssueTypeDDL {
		return false
	}
	return len(ddlDataSourceIDs(it.NeedRollback, it.InstanceID)) > 1
}

// progressSnapshotLocked 拷贝进度时带上此刻的完成数和失败数。调用方须持有 live.mu。
func progressSnapshotLocked(live *ddlLive) store.ExecProgress {
	if live == nil {
		return store.ExecProgress{}
	}
	if live.prog == nil {
		live.prog = &store.ExecProgress{}
	}
	live.prog.Done = live.doneN
	live.prog.Failed = live.failN
	return *live.prog
}
