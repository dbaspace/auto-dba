package srcluster

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"auto-dba/internal/store"
	"github.com/go-mysql-org/go-mysql/mysql"
	"github.com/go-mysql-org/go-mysql/server"
	"github.com/google/uuid"
)

type mockMaintenanceFE struct {
	server.EmptyHandler
	fault     atomic.Bool
	stopped   atomic.Bool
	dropped   atomic.Bool
	added     atomic.Bool
	joined    atomic.Bool
	mutations atomic.Int32
}

func (f *mockMaintenanceFE) HandleQuery(q string) (*mysql.Result, error) {
	if !strings.HasPrefix(q, "SHOW PROC '/frontends'") {
		f.mutations.Add(1)
		if q == `ALTER SYSTEM DROP FOLLOWER "127.0.0.3:9010"` && f.dropped.CompareAndSwap(false, true) {
			return &mysql.Result{}, nil
		}
		if q == `ALTER SYSTEM ADD FOLLOWER "127.0.0.4:9010"` && f.dropped.Load() && f.added.CompareAndSwap(false, true) {
			return &mysql.Result{}, nil
		}
		return nil, fmt.Errorf("unexpected SQL %s", q)
	}
	rows := [][]interface{}{
		{"127.0.0.1", "FOLLOWER", "true", "101", "9010", "true", "3.2.10-f61f51a"},
		{"127.0.0.2", "FOLLOWER", "true", "101", "9010", "false", "3.2.10-f61f51a"},
		{"127.0.0.3", "FOLLOWER", fmt.Sprint(!f.stopped.Load()), "101", "9010", "false", "3.2.10-f61f51a"},
	}
	if f.dropped.Load() {
		rows = rows[:2]
		rows[1][3] = "30" // retained follower is 71 behind
		if f.added.Load() {
			rows = append(rows, []interface{}{"127.0.0.4", "FOLLOWER", "true", "1", "9010", "false", "3.2.10-f61f51a"})
		}
	}
	for i := range rows {
		rows[i] = append(rows[i], "true", "1958856103")
	}
	if f.added.Load() {
		rows[2][2] = fmt.Sprint(f.joined.Load())
		rows[2][7] = fmt.Sprint(f.joined.Load())
	}
	if f.fault.Load() && !f.dropped.Load() {
		rows[2][2], rows[2][3], rows[2][6], rows[2][7] = "false", "0", nil, "false"
	}
	rs, err := mysql.BuildSimpleResultset([]string{"IP", "Role", "Alive", "ReplayedJournalId", "EditLogPort", "IsMaster", "Version", "Join", "ClusterId"}, rows, false)
	return &mysql.Result{Resultset: rs}, err
}

// Explicitly opt in with a disposable local PostgreSQL database, never app config.
func TestSrMaintenanceRoundTrip(t *testing.T) {
	dsn := os.Getenv("AUTO_DBA_SR_TEST_DSN")
	if dsn == "" {
		t.Skip("requires isolated AUTO_DBA_SR_TEST_DSN")
	}
	db, err := store.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	fe := &mockMaintenanceFE{}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, x := ln.Accept()
			if x != nil {
				return
			}
			go func() {
				defer c.Close()
				conn, x := server.NewConn(c, "root", "", fe)
				if x == nil {
					for conn.HandleCommand() == nil {
					}
				}
			}()
		}
	}()
	var cleaned, armed, enabled atomic.Int32
	var stops atomic.Int32
	var failStart, failStop atomic.Bool
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/sr/fe/inspect" {
			var req map[string]string
			_ = json.NewDecoder(r.Body).Decode(&req)
			fmt.Fprintf(w, "{\"home\":%q,\"verified\":true,\"major\":11,\"pid\":15,\"state\":\"active\"}", req["home"])
			return
		}
		if r.URL.Path == "/v1/sr/fe/service" {
			var req map[string]string
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
			}
			switch req["action"] {
			case "arm":
				if req["helper"] != "127.0.0.1:9010" {
					t.Error(req)
				}
				armed.Add(1)
				fmt.Fprint(w, `{"ok":true,"message":"start"}`)
				return
			case "clean":
				cleaned.Add(1)
			case "verify":
				if cleaned.Load() == 0 {
					t.Error("verified before cleanup")
				}
			case "check":
			default:
				t.Error(req)
			}
		}
		if r.URL.Path == "/v1/sr/java/check" {
			fmt.Fprint(w, `{"ok":true,"major":11,"version":"11","system_checked":true,"system_major":11,"compiler_ok":true}`)
			return
		}
		if r.URL.Path == "/v1/sr/java/install" || r.URL.Path == "/v1/sr/exec" {
			t.Error("unexpected mutation", r.URL.Path)
		}
		if r.URL.Path == "/v1/sr/systemd/ctrl" {
			var req SystemdCtrlReq
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
			}
			if req.Unit != "fe-test" {
				t.Errorf("unexpected service %q", req.Unit)
			}
			switch req.Action {
			case "stop":
				if failStop.Load() {
					http.Error(w, "stop failed", 500)
					return
				}
				fe.stopped.Store(true)
				stops.Add(1)
			case "start":
				if failStart.Load() {
					http.Error(w, "test start failure", 500)
					return
				}
				fe.stopped.Store(false)
				if fe.added.Load() {
					fe.joined.Store(true)
				}
			case "enable":
				enabled.Add(1)
			case "reset-failed", "status":
			default:
				t.Errorf("unexpected action %s", req.Action)
			}
		}
		fmt.Fprint(w, `{"ok":true,"message":"Active: active"}`)
	}))
	defer agent.Close()
	a := &store.SrAgent{HostInstID: uuid.NewString(), Name: uuid.NewString(), BaseURL: agent.URL}
	if err = db.CreateSrAgent(a); err != nil {
		t.Fatal(err)
	}
	defer db.DeleteSrAgent(a.ID)
	cl := &store.SrCluster{TenantID: store.DefaultTenantID, Name: uuid.NewString(), FeHost: "127.0.0.1", Environment: "prod", Version: "3.2.10", FeQueryPort: ln.Addr().(*net.TCPAddr).Port, Status: store.SrClusterReady}
	if err = db.CreateSrCluster(cl); err != nil {
		t.Fatal(err)
	}
	defer db.DeleteSrCluster(cl.ID)
	defer db.Exec("DELETE FROM tbl_sr_node_maintenances WHERE cluster_id=?", cl.ID)
	n := &store.SrNode{ClusterID: cl.ID, Host: "127.0.0.3", Component: "fe", AgentID: a.ID, HostInstanceID: a.HostInstID, Status: store.SrNodeReady, EditPort: 9010, SystemdUnit: "fe-test"}
	if err = db.CreateSrNode(n); err != nil {
		t.Fatal(err)
	}
	engine := New(db, "", Config{})
	if _, err = engine.StartNodeStop(cl.ID, n.ID, "test"); err == nil {
		t.Fatal("direct stop allowed")
	}
	preview, err := engine.PrecheckFE(context.Background(), cl, n, "remove_node")
	if err != nil || preview.TwoVoter == nil || preview.TwoVoter.Version != "3.2.10-f61f51a" || len(preview.Warnings) != 0 {
		t.Fatalf("remove precheck: %+v %v", preview, err)
	}
	wait := func(id string) string {
		t.Helper()
		for i := 0; i < 200; i++ {
			ch, x := db.GetSrChange(id)
			if x != nil {
				t.Fatal(x)
			}
			if ch.Status == store.SrChangeFailed || ch.Status == store.SrChangeSuccess {
				t.Log(ch.LogText)
				return ch.Status
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatal("change timeout")
		return ""
	}
	enter := func() string {
		id, x := engine.StartMaintenance(n, "test", MaintenanceRequest{IssueID: uuid.NewString(), Host: n.Host, Role: "FOLLOWER", Minutes: 60, Reason: "test"})
		if x != nil {
			t.Fatal(x)
		}
		return id
	}
	first, second := enter(), enter()
	if wait(first) == wait(second) || stops.Load() != 1 {
		t.Fatal("expected exactly one successful maintenance")
	}
	m, err := db.ActiveSrMaintenance(cl.ID)
	if err != nil || m == nil || m.Status != "active" {
		t.Fatalf("maintenance %+v %v", m, err)
	}
	if err = db.ExtendSrMaintenance(m.ID, "test", 60); err != nil {
		t.Fatal(err)
	}
	m, err = db.ActiveSrMaintenance(cl.ID)
	if err != nil || m.ExpectedEndAt-m.StartedAt != 7200 {
		t.Fatalf("extension %+v %v", m, err)
	}
	for i := 0; i < 2; i++ {
		claimed, x := db.ClaimSrNotice(*m, m.ExpectedEndAt-100)
		if x != nil || claimed != (i == 0) {
			t.Fatalf("notice %v %v", claimed, x)
		}
	}
	failStart.Store(true)
	failed, x := engine.StartMaintenance(n, "operator", MaintenanceRequest{ID: m.ID, Host: n.Host})
	if x != nil || wait(failed) != store.SrChangeFailed {
		t.Fatalf("expected failed start %v", x)
	}
	m, err = db.ActiveSrMaintenance(cl.ID)
	if err != nil || m == nil || m.Status != "recovery_failed" || m.Error == "" {
		t.Fatalf("lost recovery failure: %+v %v", m, err)
	}
	failStart.Store(false)
	// A new engine must be able to recover using only persisted state.
	id, err := New(db, "", Config{}).StartMaintenance(n, "operator", MaintenanceRequest{ID: m.ID, Host: n.Host})
	if err != nil || wait(id) != store.SrChangeSuccess {
		t.Fatalf("end failed %v", err)
	}
	if m, err = db.ActiveSrMaintenance(cl.ID); err != nil || m != nil || fe.stopped.Load() || fe.mutations.Load() != 0 {
		t.Fatalf("end %+v %v", m, err)
	}

	t.Run("approved removal", func(t *testing.T) {
		ctx := context.Background()
		otherAgent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			t.Errorf("unexpected request to retained FE agent %s", r.URL.Path)
			http.Error(w, "unexpected", 500)
		}))
		defer otherAgent.Close()
		other := &store.SrAgent{HostInstID: uuid.NewString(), Name: uuid.NewString(), BaseURL: otherAgent.URL}
		if err := db.CreateSrAgent(other); err != nil {
			t.Fatal(err)
		}
		defer db.DeleteSrAgent(other.ID)
		retained := &store.SrNode{ClusterID: cl.ID, Host: "127.0.0.2", Component: "fe", AgentID: other.ID, HostInstanceID: other.HostInstID, Status: store.SrNodeReady, EditPort: 9010, SystemdUnit: "fe-retained"}
		if err := db.CreateSrNode(retained); err != nil {
			t.Fatal(err)
		}
		defer db.DeleteSrNode(retained.ID)
		fe.fault.Store(true)
		p, err := engine.PrecheckFE(ctx, cl, n, "remove_node")
		if err != nil || p.TwoVoter == nil {
			t.Fatalf("precheck %+v %v", p, err)
		}
		if _, err = engine.StartRemoveNode(cl.ID, n.ID, "test", true); err == nil {
			t.Fatal("direct API bypass")
		}
		approval := TwoVoterApproval{Plan: *preview.TwoVoter, ClusterName: cl.Name, TrafficConfirmed: true, RiskConfirmed: true}
		content, _ := json.Marshal(map[string]any{"action": "remove_node", "node_id": n.ID, "host": n.Host, "cluster_id": cl.ID, "role": "FOLLOWER", "two_voter_approval": approval})
		// Reapproval of a legacy ticket must ignore the retired evidence field.
		content = []byte(strings.Replace(string(content), `"plan":{`, `"plan":{"evidence":"legacy",`, 1))
		issue := &store.Issue{IssueType: store.IssueTypeSrCluster, DBName: cl.ID, TenantID: cl.TenantID, Submitter: "test", AssignedTo: "approver", Description: "retire node", SQLContent: string(content)}
		if err = db.CreateIssue(issue); err != nil {
			t.Fatal(err)
		}
		defer db.Exec("DELETE FROM tbl_issues WHERE id=?", issue.ID)
		remove := func() (string, error) { return engine.StartTwoVoterRemoval(cl.ID, n.ID, "test", issue.ID) }
		if _, err = remove(); err == nil {
			t.Fatal("unapproved issue")
		}
		if err = db.UpdateIssueStatus(issue.ID, store.StatusRunning, ""); err != nil {
			t.Fatal(err)
		}
		failStop.Store(true)
		id, err := remove()
		if err != nil {
			t.Fatal(err)
		}
		if wait(id) != store.SrChangeFailed || fe.mutations.Load() != 1 || stops.Load() != 1 {
			t.Fatal("expected partial failure after DROP")
		}
		leader := &store.SrNode{Host: "127.0.0.1", EditPort: 9010, ClusterID: cl.ID, Component: "fe", IsPrimaryFE: true, Status: "ready"}
		if err = db.CreateSrNode(leader); err != nil {
			t.Fatal(err)
		}
		defer db.DeleteSrNode(leader.ID)
		diff, x := engine.PreviewFEMembers(ctx, cl)
		if x != nil || len(diff.Missing) != 1 || diff.Missing[0].ID != n.ID {
			t.Fatalf("preview %+v %v", diff, x)
		}
		if _, x = engine.CleanMissingFE(ctx, cl, *n, diff.Key, "test"); x == nil {
			t.Fatal("cleaned a target with active issue")
		}
		failStop.Store(false)
		if err = engine.RetryChange(id); err != nil {
			t.Fatal(err)
		}
		if wait(id) != store.SrChangeSuccess || fe.mutations.Load() != 1 || stops.Load() != 2 {
			t.Fatalf("unexpected mutation count %d or stops %d", fe.mutations.Load(), stops.Load())
		}
		if node, err := db.GetSrNode(n.ID); node != nil || err != nil {
			t.Fatalf("target still registered %v", err)
		}
		if node, x := db.GetSrNode(retained.ID); x != nil || node == nil || node.Status != store.SrNodeReady || node.AgentID != other.ID {
			t.Fatalf("retained FE changed %+v %v", node, x)
		}
		if err = db.UpdateIssueStatus(issue.ID, store.StatusExecuted, ""); err != nil {
			t.Fatal(err)
		}
		shadow := *n
		shadow.ID = ""
		shadow.Status = store.SrNodeFailed
		if err = db.CreateSrNode(&shadow); err != nil {
			t.Fatal(err)
		}
		before := fe.mutations.Load()
		pending := shadow
		pending.ID = ""
		pending.Host = "127.0.0.9"
		pending.Status = store.SrNodePending
		if err = db.CreateSrNode(&pending); err != nil {
			t.Fatal(err)
		}
		defer db.DeleteSrNode(pending.ID)
		snapshot, x := engine.PreviewFEMembers(ctx, cl)
		if x != nil || len(snapshot.Missing) != 1 || snapshot.Missing[0].ID != shadow.ID {
			t.Fatal(snapshot, x)
		}
		if _, x = engine.CleanMissingFE(ctx, cl, shadow, "stale", "test"); x == nil {
			t.Fatal("stale preview")
		}
		if _, x = engine.CleanMissingFE(ctx, cl, shadow, snapshot.Key, "test"); x != nil {
			t.Fatal(x)
		}
		if got, x := db.GetSrNode(shadow.ID); x != nil || got != nil || fe.mutations.Load() != before || stops.Load() != 2 {
			t.Fatal("cleanup mutated production state", got, x)
		}
		current := []store.SrNode{*leader, *retained, shadow}
		cp := *cl
		identity, _, x := engine.AlignRegistration(ctx, &cp, current)
		if x != nil || identity != "1958856103" || !current[0].IsPrimaryFE || current[2].Status != "detached" {
			t.Fatal(current, x)
		}
		for _, key := range []string{"restart_node_a", "rollback_node_a"} {
			voter := &store.SrNode{Host: "127.0.0.2", Component: "fe"}
			ch := &store.SrChange{Steps: []store.SrChangeStep{{NodeID: "a", StepKey: key}}}
			if engine.guardDisruptiveFE(ctx, cl, ch, map[string]*store.SrNode{"a": voter}) == nil {
				t.Fatal("dual voter guard", key)
			}
		}
		if engine.checkUpgradeVoters(ctx, cl) == nil {
			t.Fatal("dual voter upgrade allowed")
		}
		target := *n
		target.ID = uuid.NewString()
		target.Host = "127.0.0.4"
		target.Status = store.SrNodePending
		rel := store.SrRelease{Version: "3.2.10-" + uuid.NewString(), JDKMin: "1.8", Enabled: true}
		if err = db.CreateSrRelease(&rel); err != nil {
			t.Fatal(err)
		}
		defer db.DeleteSrRelease(rel.ID)
		cl.ReleaseID = rel.ID
		if err = db.UpdateSrCluster(cl); err != nil {
			t.Fatal(err)
		}
		checks := engine.PrecheckAddNode(ctx, cl.ID, AddNodeCheckInput{Node: &target, HostInstanceID: a.HostInstID, AssignedTo: "test"})
		if item := checks.Get("fe_journal"); item == nil || item.Level != "warn" || checks.Failed("fe_count", "fe_leader", "fe_quorum", "fe_journal") != nil {
			t.Fatalf("unexpected FE precheck %+v", checks)
		}
		for _, check := range []func(context.Context, *store.SrCluster, *store.SrNode, string) (FECheck, error){engine.PrecheckFE, engine.CheckFE} {
			if p, err = check(ctx, cl, &target, "add_node"); err != nil || p.After != 3 || !strings.Contains(p.Journal, "71") {
				t.Fatalf("2->3 expansion %+v %v", p, err)
			}
		}
		if item := checks.Get("fe_jdk"); item == nil || !item.OK {
			t.Fatal(checks)
		}
		if err = db.CreateSrNode(&target); err != nil {
			t.Fatal(err)
		}
		defer db.DeleteSrNode(target.ID)
		add := &store.SrChange{Type: store.SrChangeAddFE, Steps: []store.SrChangeStep{{StepKey: "prepare_fe_" + target.ID}}}
		for _, key := range []string{"agents_health", "precheck_all", "add_follower_" + target.ID, "start_follower_" + target.ID, "verify_frontends"} {
			step := &store.SrChangeStep{StepKey: key, NodeID: target.ID}
			if err = engine.runCheckedStep(ctx, add, cl, map[string]*store.SrNode{target.ID: &target}, []store.SrNode{*retained, target}, step); err != nil {
				t.Fatal(key, err)
			}
			if key == "verify_frontends" && !strings.Contains(step.LogText, "落后 100") {
				t.Fatal(step.LogText)
			}
		}
		if armed.Load() != 1 || cleaned.Load() != 1 || enabled.Load() != 1 || target.Status != store.SrNodeReady {
			t.Fatal("FE not started via managed service")
		}
		if !fe.added.Load() || fe.mutations.Load() != 2 {
			t.Fatal("expected only one DROP and one ADD")
		}
	})
}
