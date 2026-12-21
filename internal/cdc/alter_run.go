package cdc

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"auto-dba/internal/store"
)

// Persist only the ordered paths and Kafka identifiers, never the full SHOW CREATE.
type alterProtected struct {
	Paths []string
	Topic string
	Group string
}

func protectedSettings(create string, paths []string) alterProtected {
	s := alterProtected{Paths: paths}
	heads := rlKafkaHeadRE.FindAllStringIndex(create, -1)
	if len(heads) == 0 {
		return s
	}
	for _, pair := range rlPairRE.FindAllStringSubmatch(create[heads[len(heads)-1][1]:], -1) {
		switch strings.ToLower(pair[1]) {
		case "kafka_topic":
			s.Topic = pair[2]
		case "property.group.id", "group.id":
			s.Group = pair[2]
		}
	}
	return s
}

func (s alterProtected) check(actual alterProtected) error {
	if !slices.Equal(s.Paths, actual.Paths) {
		return fmt.Errorf("JSONPaths 内容或顺序发生变化")
	}
	if s.Topic != actual.Topic || s.Group != actual.Group {
		return fmt.Errorf("Kafka Topic 或消费组发生变化")
	}
	return nil
}

// Persist only the mapping and progress, never Kafka credentials.
type alterRecord struct {
	Protected                                                       *alterProtected `json:"protected,omitempty"`
	ID, Original, Stage, Before, After, Progress, Verified, Current string
	PausedAt                                                        time.Time
	Owned                                                           bool
	Errors                                                          int64
}
type alterRun struct {
	jobs           map[string]*alterRecord
	db             *sql.DB
	target         string
	sqls           *[]string
	save           func() error
	checkRetention func(context.Context, AlterRLPlan, string) error
}

func newAlterRun(o *Orchestrator, t *store.CDCTask, extra map[string]string, db *sql.DB, target string, sqls *[]string) (*alterRun, error) {
	r := &alterRun{jobs: map[string]*alterRecord{}, db: db, target: target, sqls: sqls}
	if raw := extra["alter_rl_records"]; raw != "" {
		if json.Unmarshal([]byte(raw), &r.jobs) != nil || r.jobs == nil {
			return nil, fmt.Errorf("加列检查记录无法读取")
		}
	}
	r.checkRetention = checkAlterRetention
	r.save = func() error {
		data, err := json.Marshal(r.jobs)
		if err != nil {
			return err
		}
		extra["alter_rl_records"] = string(data)
		text, _ := splitCDCDesc(t.Description)
		raw, err := json.Marshal(extra)
		if err != nil {
			return err
		}
		t.Description = strings.TrimSpace(text + "\n-- auto-dba-cdc:" + string(raw))
		return o.Store.UpdateCDCDescription(t.ID, t.Description)
	}
	return r, nil
}

func progressValues(text string) (map[string]int64, error) {
	var raw map[string]json.RawMessage
	if json.Unmarshal([]byte(text), &raw) != nil || len(raw) == 0 {
		return nil, fmt.Errorf("无法确认分区位点")
	}
	out := map[string]int64{}
	for k, v := range raw {
		id, e := strconv.Atoi(k)
		val := strings.Trim(string(v), "\"")
		if val == "OFFSET_ZERO" {
			val = "-1"
		}
		n, err := strconv.ParseInt(val, 10, 64)
		if e != nil || id < 0 || err != nil || n < -1 {
			return nil, fmt.Errorf("分区 %s 无有效数字位点", k)
		}
		out[k] = n
	}
	return out, nil
}

func checkProgress(before, after string, running bool) error {
	a, err := progressValues(before)
	if err != nil {
		return err
	}
	b, err := progressValues(after)
	if err != nil {
		return err
	}
	if len(a) != len(b) {
		return fmt.Errorf("分区数变化")
	}
	for k, n := range a {
		m, ok := b[k]
		if !ok || m < n || (!running && m != n) {
			return fmt.Errorf("分区 %s 位点异常，请人工核实", k)
		}
	}
	return nil
}

func errorRows(job TargetRoutineLoad) int64 {
	var stats struct{ ErrorRows int64 }
	_ = json.Unmarshal([]byte(job.Statistic), &stats)
	return stats.ErrorRows
}
func (r *alterRun) exec(ctx context.Context, sql string) error {
	*r.sqls = append(*r.sqls, sql)
	_, err := r.db.ExecContext(ctx, strings.TrimSuffix(sql, ";"))
	return err
}
func (r *alterRun) read(ctx context.Context, p AlterRLPlan) (TargetRoutineLoad, error) {
	jobs, err := ListTargetRoutineLoads(ctx, r.db, r.target)
	if err != nil {
		return TargetRoutineLoad{}, err
	}
	job, ok := findRLJob(jobs, p.Name, true)
	if !ok || job.JobID != p.job.JobID || job.Table != p.job.Table || !slices.Equal(job.Topics, p.job.Topics) {
		return job, fmt.Errorf("%s 作业已变化", p.Name)
	}
	return job, nil
}
func (r *alterRun) execute(ctx context.Context, groups [][]AlterRLPlan, addAndWait func() error) error {
	if err := r.pause(ctx, groups); err != nil {
		return err
	}
	if err := addAndWait(); err != nil {
		return err
	}
	return r.apply(ctx, groups)
}

func (r *alterRun) pause(ctx context.Context, groups [][]AlterRLPlan) error {
	seen := map[string]bool{}
	for _, plans := range groups {
		for _, p := range plans {
			seen[p.Name] = true
			a := r.jobs[p.Name]
			if a == nil {
				a = &alterRecord{ID: p.job.JobID, Original: p.job.State, Before: p.before, After: p.after, Stage: "PRECHECK", Errors: errorRows(p.job)}
				r.jobs[p.Name] = a
			}
			if a.Protected == nil {
				// Older retry records predate the path snapshot.
				a.Protected = &p.protected
			} else if err := a.Protected.check(p.protected); err != nil {
				return fmt.Errorf("%s 重试前核验失败：%w", p.Name, err)
			}
			if a.ID != p.job.JobID || (!sameMapping(p.before, a.Before) && !sameMapping(p.before, a.After)) || !sameMapping(a.After, p.after) {
				return fmt.Errorf("%s 作业或列映射已变化", p.Name)
			}
			if p.AlterSQL == "" && !a.Owned && a.Progress == "" {
				a.Stage = "SKIP"
				continue
			}
			if r.checkRetention != nil && a.Stage != "SUCCESS" && (p.PauseSQL != "" || a.Owned) {
				if err := r.checkRetention(ctx, p, p.job.Progress); err != nil {
					return fmt.Errorf("%s: %w", p.Name, err)
				}
			}
			if _, err := progressValues(p.job.Progress); err != nil {
				return fmt.Errorf("%s: %w", p.Name, err)
			}
		}
	}
	for name := range r.jobs {
		if !seen[name] {
			return fmt.Errorf("%s 已不在本次计划中", name)
		}
	}
	if err := r.save(); err != nil {
		return err
	}
	for _, plans := range groups {
		for _, p := range plans {
			a := r.jobs[p.Name]
			if a.Stage == "SKIP" {
				continue
			}
			job, err := r.read(ctx, p)
			if err != nil {
				return err
			}
			if a.Stage == "SUCCESS" && p.AlterSQL == "" {
				continue
			}
			if job.State != "PAUSED" {
				if p.AlterSQL == "" && a.Owned && a.Verified != "" {
					continue
				}
				if p.PauseSQL == "" || a.Progress != "" {
					return fmt.Errorf("%s 暂停状态已变化", p.Name)
				}
				a.Stage = "PAUSE"
				if err = r.save(); err != nil {
					return err
				}
				if err = r.exec(ctx, p.PauseSQL); err != nil {
					return fmt.Errorf("%s 暂停失败: %w", p.Name, err)
				}
				a.Owned = true
				a.PausedAt = time.Now().UTC()
				if err = r.save(); err != nil {
					return err
				}
			} else if !a.Owned && a.Original != "PAUSED" {
				return fmt.Errorf("%s 暂停来源不明，请核实", p.Name)
			}
			stable, err := waitRoutineLoadPaused(ctx, r.db, r.target, p.Name)
			if err != nil {
				return err
			}
			last, err := r.read(ctx, p)
			if err != nil {
				return err
			}
			if last.State != "PAUSED" || last.Progress != stable.Progress {
				return fmt.Errorf("%s 暂停后位点未稳定", p.Name)
			}
			if stable.JobID != a.ID {
				return fmt.Errorf("%s 作业 ID 已变化", p.Name)
			}
			if a.Progress == "" {
				a.Progress = stable.Progress
			}
			if err = checkProgress(job.Progress, stable.Progress, true); err != nil {
				return err
			}
			if err = checkProgress(a.Progress, stable.Progress, false); err != nil {
				return err
			}
			a.Stage = "WAIT_SCHEMA"
			if err = r.save(); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r *alterRun) apply(ctx context.Context, groups [][]AlterRLPlan) error {
	var failed []string
	for _, plans := range groups {
		for _, p := range plans {
			a := r.jobs[p.Name]
			if a.Stage == "SKIP" || a.Stage == "SUCCESS" {
				continue
			}
			if err := r.update(ctx, p, a); err != nil {
				failed = append(failed, p.Name+" "+a.Stage+": "+err.Error())
				a.Stage = "FAILED_" + strings.TrimPrefix(a.Stage, "FAILED_")
			} else {
				a.Stage = "SUCCESS"
			}
			if err := r.save(); err != nil {
				return err
			}
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("加列后仍有未完成作业：%s", strings.Join(failed, "；"))
	}
	return nil
}

func (r *alterRun) update(ctx context.Context, p AlterRLPlan, a *alterRecord) error {
	job, err := r.read(ctx, p)
	if err != nil {
		return err
	}
	if job.State == "PAUSED" {
		if err = checkProgress(a.Progress, job.Progress, false); err != nil {
			return err
		}
		if p.AlterSQL != "" {
			a.Stage = "ALTER_RL"
			if err = r.save(); err != nil {
				return err
			}
			if err = r.verifyMapping(ctx, p, a.Before); err != nil {
				return err
			}
			if err = r.exec(ctx, p.AlterSQL); err != nil {
				return err
			}
		}
		a.Stage = "VERIFY"
		if err = r.save(); err != nil {
			return err
		}
		if err = r.verifyMapping(ctx, p, a.After); err != nil {
			return err
		}
		job, err = r.read(ctx, p)
		if err != nil {
			return err
		}
		if job.State != "PAUSED" {
			return fmt.Errorf("校验时作业未暂停")
		}
		if err = checkProgress(a.Progress, job.Progress, false); err != nil {
			return err
		}
		a.Verified = job.Progress
		if !a.Owned {
			return nil
		}
		if r.checkRetention != nil {
			if err = r.checkRetention(ctx, p, a.Verified); err != nil {
				return err
			}
		}
		a.Stage = "RESUME"
		if err = r.save(); err != nil {
			return err
		}
		if err = r.exec(ctx, "RESUME ROUTINE LOAD FOR "+rlQualified(r.target, p.Name)+";"); err != nil {
			return err
		}
	} else if !a.Owned || a.Verified == "" {
		return fmt.Errorf("作业意外恢复")
	}
	a.Stage = "CHECK_PROGRESS"
	if err = r.save(); err != nil {
		return err
	}
	for i := 0; i < 30; i++ {
		job, err = r.read(ctx, p)
		if err != nil {
			return err
		}
		if job.State == "RUNNING" {
			a.Current = job.Progress
			if errorRows(job) > a.Errors {
				return fmt.Errorf("错误行数增加，请核查")
			}
			return checkProgress(a.Verified, job.Progress, true)
		}
		if job.State == "PAUSED" {
			return fmt.Errorf("作业再次暂停，请核实")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return fmt.Errorf("等待恢复运行超时")
}

func (r *alterRun) verifyMapping(ctx context.Context, p AlterRLPlan, want string) error {
	sql, err := ShowCreateRoutineLoad(ctx, r.db, r.target, p.Name)
	if err != nil {
		return err
	}
	paths, err := liveMappingPaths(sql)
	if err != nil {
		return err
	}
	if err = p.protected.check(protectedSettings(sql, paths)); err != nil {
		return fmt.Errorf("%s：%w，保持暂停", p.Name, err)
	}
	parts, err := mappingParts(sql)
	if err != nil {
		return err
	}
	if !sameMapping(strings.Join(parts, ", "), want) {
		return fmt.Errorf("实际列映射与计划不一致，保持暂停")
	}
	return nil
}
