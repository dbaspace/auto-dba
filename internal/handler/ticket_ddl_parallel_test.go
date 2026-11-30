package handler

import (
	"sync"
	"testing"

	"auto-dba/internal/store"
)

func TestDDLJobsByInstanceKeepsOrder(t *testing.T) {
	jobs := []ddlExecJob{
		{id: "a", dbName: "a1"},
		{id: "b", dbName: "b1"},
		{id: "a", dbName: "a2"},
		{id: "b", dbName: "b2", skip: true},
		{id: "b", dbName: "b3", failMsg: "already failed"},
		{id: "c", dbName: "c1", failMsg: "missing"},
		{id: "b", dbName: "b4"},
	}
	groups := ddlJobsByInstance(jobs)
	if len(groups) != 2 {
		t.Fatalf("groups=%d, want 2", len(groups))
	}
	if len(groups[0]) != 2 || groups[0][0].dbName != "a1" || groups[0][1].dbName != "a2" || groups[0][0].id != "a" {
		t.Fatalf("instance a order: %+v", groups[0])
	}
	if len(groups[1]) != 2 || groups[1][0].dbName != "b1" || groups[1][1].dbName != "b4" || groups[1][0].id != "b" {
		t.Fatalf("instance b order: %+v", groups[1])
	}
}

func TestDDLRunHaltOneKeepsTheOther(t *testing.T) {
	run := beginDDLRun("issue-halt", []string{"a", "b"})
	defer endDDLRun("issue-halt")
	if ddlRunOf("issue-halt") == nil {
		t.Fatal("run registered")
	}
	if !run.startInstance("a") || !run.startInstance("b") {
		t.Fatal("both instances start")
	}
	run.noteSession("a", ddlSession{InstanceID: "a", SessionID: 11})
	run.noteSession("b", ddlSession{InstanceID: "b", SessionID: 22})

	if !run.halt([]string{"a"}) {
		t.Fatal("b is still running, ticket stays running")
	}
	if run.ticketStopped() {
		t.Fatal("ticket stays running while b is running")
	}
	if !run.halted("a") || run.halted("b") {
		t.Fatal("only the selected instance is halted")
	}
	if run.startInstance("a") {
		t.Fatal("halted instance must not start again")
	}
	gotA := run.sessionsOf([]string{"a"})
	gotB := run.sessionsOf([]string{"b"})
	if len(gotA) != 1 || gotA[0].SessionID != 11 {
		t.Fatalf("selected session %+v", gotA)
	}
	if len(gotB) != 1 || gotB[0].SessionID != 22 {
		t.Fatalf("other session %+v", gotB)
	}
	run.clearSession("a")
	if len(run.sessionsOf([]string{"a"})) != 0 {
		t.Fatal("selected session cleared")
	}
	if len(run.sessionsOf([]string{"b"})) != 1 {
		t.Fatal("other session remains")
	}
	if run.halt([]string{"b"}) {
		t.Fatal("both unfinished instances are halted, ticket should stop")
	}
	if !run.ticketStopped() {
		t.Fatal("stopping every unfinished instance marks the ticket stopped")
	}
	if !run.halted("b") {
		t.Fatal("b halted")
	}
}

func TestDDLHaltSkipsFinishedInstance(t *testing.T) {
	run := beginDDLRun("issue-done", []string{"a", "b"})
	defer endDDLRun("issue-done")
	run.finishInstance("a")
	if !run.startInstance("b") {
		t.Fatal("b starts")
	}
	if !run.halt([]string{"a"}) {
		t.Fatal("b is still running")
	}
	if run.halted("a") {
		t.Fatal("finished instance stays done")
	}
	if run.halted("b") {
		t.Fatal("unselected instance keeps running")
	}
}

func TestDDLStopByInstanceOnlyMultiDDL(t *testing.T) {
	multi := &store.Issue{IssueType: store.IssueTypeDDL, NeedRollback: `{"data_source_ids":["a","b"]}`}
	if !ddlStopByInstance(multi) {
		t.Fatal("multi-instance ddl stops by selection")
	}
	single := &store.Issue{IssueType: store.IssueTypeDDL, NeedRollback: `{"data_source_ids":["a"]}`}
	if ddlStopByInstance(single) {
		t.Fatal("single-instance ddl stops the whole ticket")
	}
	dml := &store.Issue{IssueType: store.IssueTypeDML, NeedRollback: `{"data_source_ids":["a","b"]}`}
	if ddlStopByInstance(dml) {
		t.Fatal("dml stops the whole ticket")
	}
}

func TestProgressSnapshotUsesLatestCounts(t *testing.T) {
	live := &ddlLive{prog: &store.ExecProgress{Done: 1, Failed: 0, CurrentDB: "old"}}
	live.doneN = 1
	stale := progressSnapshotLocked(live)
	live.mu.Lock()
	live.doneN = 3
	live.failN = 1
	live.prog.CurrentDB = "db_new"
	fresh := progressSnapshotLocked(live)
	live.mu.Unlock()
	if stale.Done != 1 || stale.Failed != 0 {
		t.Fatalf("stale snapshot %+v", stale)
	}
	if fresh.Done != 3 || fresh.Failed != 1 || fresh.CurrentDB != "db_new" {
		t.Fatalf("fresh snapshot %+v", fresh)
	}
	if fresh.Done < stale.Done || fresh.Failed < stale.Failed {
		t.Fatal("latest snapshot went backwards")
	}
}

func TestParallelProgressSnapshotsStayMonotonic(t *testing.T) {
	live := &ddlLive{prog: &store.ExecProgress{}}
	var saved []int
	var failed []int
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			live.mu.Lock()
			live.doneN++
			if live.doneN%2 == 0 {
				live.failN++
			}
			cp := progressSnapshotLocked(live)
			saved = append(saved, cp.Done)
			failed = append(failed, cp.Failed)
			live.mu.Unlock()
		}()
	}
	wg.Wait()
	for i, n := range saved {
		if n != i+1 {
			t.Fatalf("save[%d]=%d want %d; sequence %v", i, n, i+1, saved)
		}
		if i > 0 && failed[i] < failed[i-1] {
			t.Fatalf("failed went backwards at %d: %v", i, failed)
		}
	}
}
