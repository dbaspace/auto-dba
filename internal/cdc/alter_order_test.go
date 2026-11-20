package cdc

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"sync"
	"testing"
)

type recDriver struct {
	mu    sync.Mutex
	execs []string
	fail  func(q string) error
}

func (d *recDriver) Open(string) (driver.Conn, error) { return &recConn{d: d}, nil }

type recConn struct{ d *recDriver }

func (c *recConn) Prepare(q string) (driver.Stmt, error) { return &recStmt{d: c.d, q: q}, nil }
func (c *recConn) Close() error                          { return nil }
func (c *recConn) Begin() (driver.Tx, error)             { return nil, errors.New("no tx") }

type recStmt struct {
	d *recDriver
	q string
}

func (s *recStmt) Close() error  { return nil }
func (s *recStmt) NumInput() int { return -1 }
func (s *recStmt) Exec([]driver.Value) (driver.Result, error) {
	s.d.mu.Lock()
	s.d.execs = append(s.d.execs, s.q)
	s.d.mu.Unlock()
	if s.d.fail != nil {
		if err := s.d.fail(s.q); err != nil {
			return nil, err
		}
	}
	return driver.RowsAffected(0), nil
}
func (s *recStmt) Query([]driver.Value) (driver.Rows, error) { return nil, errors.New("no query") }

var recSeq struct {
	sync.Mutex
	n int
}

func openRecDB(t *testing.T, fail func(string) error) (*sql.DB, *recDriver) {
	t.Helper()
	d := &recDriver{fail: fail}
	recSeq.Lock()
	recSeq.n++
	name := "rec-" + t.Name() + "-" + string(rune('a'+recSeq.n))
	recSeq.Unlock()
	sql.Register(name, d)
	db, err := sql.Open(name, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db, d
}

const oldOrderOverride = "PAUSE ROUTINE LOAD FOR `ods`.`rl_t`;\n" +
	"STOP ROUTINE LOAD FOR `ods`.`rl_t`;\n" +
	"ALTER TABLE `ods`.`t` ADD COLUMN `c1` INT;\n" +
	"CREATE ROUTINE LOAD `ods`.`rl_t` ON `t` PROPERTIES ('format'='json') FROM KAFKA ('kafka_topic'='x');"

func TestExecAlterOverrideRunsAlterFirst(t *testing.T) {
	db, d := openRecDB(t, nil)
	var waited []string
	_, err := execAlterOverride(context.Background(), db, "ods", oldOrderOverride, func(string, string) {}, func(table string) error {
		waited = append(waited, table)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.execs) != 4 || !strings.HasPrefix(d.execs[0], "ALTER TABLE") {
		t.Fatalf("execs=%q", d.execs)
	}
	if !strings.HasPrefix(d.execs[1], "PAUSE") || !strings.HasPrefix(d.execs[2], "STOP") || !strings.HasPrefix(d.execs[3], "CREATE") {
		t.Fatalf("rl order=%q", d.execs)
	}
	if len(waited) != 1 || waited[0] != "t" {
		t.Fatalf("waited=%v", waited)
	}
}

func TestExecAlterOverrideWaitFailureSkipsRoutineLoad(t *testing.T) {
	db, d := openRecDB(t, nil)
	_, err := execAlterOverride(context.Background(), db, "ods", oldOrderOverride, func(string, string) {}, func(string) error {
		return errors.New("等待加列超时")
	})
	if err == nil || !strings.Contains(err.Error(), "超时") {
		t.Fatalf("err=%v", err)
	}
	if len(d.execs) != 1 || !strings.HasPrefix(d.execs[0], "ALTER TABLE") {
		t.Fatalf("routine load must not run, execs=%q", d.execs)
	}
}

func TestExecAlterOverrideExistingColumnStillWaits(t *testing.T) {
	db, d := openRecDB(t, func(q string) error {
		if strings.HasPrefix(q, "ALTER") {
			return errors.New("Duplicate column name 'c1'")
		}
		if strings.HasPrefix(q, "PAUSE") {
			return errors.New("routine load job not found")
		}
		return nil
	})
	waits := 0
	_, err := execAlterOverride(context.Background(), db, "ods", oldOrderOverride, func(string, string) {}, func(string) error {
		waits++
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if waits != 1 || len(d.execs) != 4 {
		t.Fatalf("waits=%d execs=%q", waits, d.execs)
	}
}

func TestPlanAlterRoutineLoadsMergeSameName(t *testing.T) {
	add := []SchemaDiffColumn{{Name: "c1", SRType: "INT", Selected: true}}
	base := AlterRLInput{Env: "prod", TopicPrefix: "pfx", Brokers: "k:9092", Conc: 2}
	a, b := base, base
	a.ParentID, a.SourceDB, a.SourceTables = "p1", "db_a", []string{"t"}
	b.ParentID, b.SourceDB, b.SourceTables = "p2", "db_b", []string{"t"}
	plans, _ := PlanAlterRoutineLoads(context.Background(), nil, "ods", "t", []string{"id"}, add, "OFFSET_END", []AlterRLInput{a, b})
	if len(plans) == 0 {
		t.Fatal("no plans")
	}
	if !strings.HasPrefix(plans[0].PauseSQL, "PAUSE ROUTINE LOAD FOR `ods`.`"+plans[0].Name+"`") {
		t.Fatalf("pause=%s", plans[0].PauseSQL)
	}
	if !strings.Contains(plans[0].CreateSQL, "pfx.public.t") || !strings.Contains(plans[0].CreateSQL, "c1") {
		t.Fatalf("create=%s", plans[0].CreateSQL)
	}
	total := 0
	for _, p := range plans {
		total += len(p.ParentIDs)
	}
	if total != 2 {
		t.Fatalf("plans=%+v", plans)
	}

	same := base
	same.ParentID, same.SourceDB, same.SourceTables = "p3", "db_a", []string{"t_2"}
	merged, warns := PlanAlterRoutineLoads(context.Background(), nil, "ods", "t", nil, add, "", []AlterRLInput{a, same})
	if len(merged) != 1 || len(merged[0].Topics) != 2 || len(merged[0].ParentIDs) != 2 {
		t.Fatalf("merged=%+v", merged)
	}
	if !strings.Contains(merged[0].CreateSQL, "pfx.public.t,pfx.public.t_2") {
		t.Fatalf("create=%s", merged[0].CreateSQL)
	}
	if len(warns) == 0 || !strings.Contains(strings.Join(warns, "\n"), "共用") {
		t.Fatalf("warns=%v", warns)
	}
}

func TestAlterCheckSQL(t *testing.T) {
	got := AlterCheckSQL("ods", "t'x")
	if got != "SHOW ALTER TABLE COLUMN FROM `ods` WHERE TableName = 't''x' ORDER BY CreateTime DESC LIMIT 1;" {
		t.Fatal(got)
	}
}
