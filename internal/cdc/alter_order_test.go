package cdc

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
)

type recDriver struct {
	query func(string) (driver.Rows, error)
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
func (s *recStmt) Query([]driver.Value) (driver.Rows, error) { return s.d.query(s.q) }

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
	if steps, err := AlterSteps(plans, "ALTER TABLE t", ""); err == nil || len(steps) > 0 {
		t.Fatal("必须拒绝未经核实的作业")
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

type alterTestRows struct {
	names []string
	data  []driver.Value
}

func (r *alterTestRows) Columns() []string { return r.names }
func (r *alterTestRows) Close() error      { return nil }
func (r *alterTestRows) Next(dest []driver.Value) error {
	if r.data == nil {
		return io.EOF
	}
	copy(dest, r.data)
	r.data = nil
	return nil
}

func TestAlterInPlace(t *testing.T) {
	for _, tc := range []string{"running", "paused", "offset_changed", "job_changed", "add_failed", "alter_failed", "mapping_changed"} {
		t.Run(tc, func(t *testing.T) {
			ctx := context.Background()
			state, id, offset := "RUNNING", "42", `{"0":12,"1":20}`
			if tc == "paused" {
				state = "PAUSED"
			}
			create := "CREATE ROUTINE LOAD ods.rl_t ON t COLUMNS(id, __deleted, x = if(id > 0, 1, 0))"
			db, d := openRecDB(t, func(q string) error {
				switch {
				case strings.HasPrefix(q, "PAUSE "):
					state = "PAUSED"
				case strings.HasPrefix(q, "ALTER ROUTINE LOAD"):
					if tc == "alter_failed" {
						return errors.New("alter failed")
					}
					if tc != "mapping_changed" {
						create = "CREATE ROUTINE LOAD ods.rl_t ON t " + q[strings.Index(q, "COLUMNS"):]
					}
					if tc == "offset_changed" {
						offset = `{"0":13,"1":20}`
					}
					if tc == "job_changed" {
						id = "43"
					}
				case strings.HasPrefix(q, "RESUME "):
					state = "RUNNING"
					offset = `{"0":13,"1":21}`
				default:
					t.Fatal("unexpected SQL", q)
				}
				return nil
			})
			d.query = func(q string) (driver.Rows, error) {
				if strings.HasPrefix(q, "SHOW CREATE") {
					return &alterTestRows{[]string{"Create"}, []driver.Value{create}}, nil
				}
				return &alterTestRows{[]string{"Id", "Name", "TableName", "State", "DataSourceProperties", "Progress"}, []driver.Value{id, "rl_t", "t", state, `{"topic":"pfx.public.t"}`, offset}}, nil
			}
			plan := func() []AlterRLPlan {
				p, _ := PlanAlterRoutineLoads(ctx, db, "ods", "t", nil, []SchemaDiffColumn{{Name: "c1", PGType: "int", Selected: true}}, "OFFSET_END", []AlterRLInput{{BoundName: "rl_t", SchemaMode: "without_schema", SourceTables: []string{"t"}, TopicPrefix: "pfx"}})
				return p
			}
			p := plan()
			steps, err := AlterSteps(p, "ALTER TABLE t ADD COLUMN c1 INT", "SHOW ALTER")
			if err != nil || !strings.Contains(p[0].AlterSQL, "c1") || !strings.Contains(p[0].AlterSQL, "if(id > 0, 1, 0)") || strings.Contains(strings.Join(steps, " "), "STOP ") || strings.Contains(strings.Join(steps, " "), "CREATE ") {
				t.Fatal(steps, err)
			}
			var sqls []string
			run := alterRun{jobs: map[string]*alterRecord{}, db: db, target: "ods", sqls: &sqls, save: func() error { return nil }}
			groups := [][]AlterRLPlan{p}
			addErr := errors.New("add failed")
			err = run.execute(ctx, groups, func() error {
				if state != "PAUSED" {
					t.Fatal("ADD before pause")
				}
				if tc == "add_failed" {
					return addErr
				}
				return nil
			})
			switch tc {
			case "add_failed":
				if !errors.Is(err, addErr) || state != "PAUSED" || len(sqls) != 1 {
					t.Fatal(err, state, sqls)
				}
			case "running", "paused":
				if err != nil || id != "42" || plan()[0].AlterSQL != "" {
					t.Fatal(err, sqls)
				}
				if tc == "running" && (len(sqls) != 3 || state != "RUNNING") {
					t.Fatal(sqls)
				}
				if tc == "paused" && (len(sqls) != 1 || state != "PAUSED") {
					t.Fatal(sqls)
				}
			default:
				if err == nil || state != "PAUSED" {
					t.Fatal("unsafe resume", err, sqls)
				}
			}
		})
	}
}
