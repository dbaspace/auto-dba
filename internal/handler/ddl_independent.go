package handler

import (
	"context"
	"errors"
	"slices"
	"strings"

	"auto-dba/internal/store"
	"auto-dba/internal/ticketenv"
)

var errIndependentChanged = errors.New("生产 DDL 提交记录或目标已变化，请核对后重新建单")

// This decision is only for Submit. Previews and service discovery still
// evaluate real test evidence even when the normal form hides the picker.
func independentSubmission(required bool, expected *bool, ids []string, ref, confirmation, tableRule string, choice *scopeChoice) (bool, error) {
	if expected != nil && *expected != required {
		return false, store.ErrDDLPolicyChanged
	}
	if len(ids) > 0 || ref != "" {
		if ref != "" && (len(ids) != 0 || strings.TrimSpace(ref) == "") {
			return false, errReference
		}
		for _, id := range ids {
			if strings.TrimSpace(id) == "" {
				return false, errors.New("测试工单无效，请重新核对")
			}
		}
		return false, nil
	}
	if required {
		return false, errors.New("生产 DDL 必须选择已执行成功的测试工单")
	}
	if confirmation != "" || tableRule != "" || choice != nil {
		return false, errors.New("测试工单关联信息已失效，请刷新后重新提交")
	}
	return true, nil
}

func (h *TicketHandler) independentSnapshot(ctx context.Context, it *store.Issue, dbs []store.Database) (*store.IndependentDDL, error) {
	instances, err := h.Store.GetInstancesByIDsPageContext(ctx, ddlDataSourceIDs(it.NeedRollback, it.InstanceID))
	if err != nil {
		return nil, err
	}
	return independentTargets(it, dbs, instances, h.tenantEnvGroup(it.TenantID))
}

func independentTargets(it *store.Issue, dbs []store.Database, instances map[string]*store.Instance, group func(*store.Instance) string) (*store.IndependentDDL, error) {
	targets, engine, err := registeredPublicationTargets(it, dbs, func(id string) (*store.Instance, error) {
		inst := instances[id]
		if inst == nil || group(inst) != ticketenv.CodeProd {
			return nil, errIndependentChanged
		}
		return inst, nil
	})
	if err != nil || engine == "" || len(targets) == 0 {
		return nil, errors.New("请核对生产实例、引擎和当前租户下已登记的目标库")
	}
	if ddlShardDBPrefix(it.NeedRollback) != "" && store.NormalizeReviewEngine(engine) != "postgres" {
		return nil, errors.New("分库执行仅支持 PostgreSQL")
	}
	snapshot := &store.IndependentDDL{
		Rule: store.IndependentDDLRule, Version: 1, Basis: publicationHash(it, 1),
	}
	for _, db := range targets {
		if db.ID == "" || db.TenantID != it.TenantID || db.DBName == "" {
			return nil, errIndependentChanged
		}
		inst := instances[db.InstanceID]
		snapshot.Targets = append(snapshot.Targets, store.IndependentTarget{
			Instance: db.InstanceID, Database: db.ID, Name: db.DBName, Engine: engine,
			Domain: ddlDomainForInstance(it.NeedRollback, db.InstanceID, it.Domain),
			EnvID:  inst.EnvID, IDC: inst.IDC,
		})
	}
	slices.SortFunc(snapshot.Targets, func(a, b store.IndependentTarget) int { return strings.Compare(a.Database, b.Database) })
	return snapshot, nil
}

// Only the structured creation decision can authorize unlinked production
// execution. A later manual board link or tenant policy change has no effect.
func publicationEvidence(it *store.Issue, prod bool, events []store.DDLEvent) ([]store.DDLEvent, *store.IndependentDDL, error) {
	var links []store.DDLEvent
	var snapshot *store.IndependentDDL
	for _, e := range events {
		if e.Kind == store.PublicationKind && e.ProdID == it.ID {
			links = append(links, e)
		}
		if e.Independent == nil || (e.ProdID != it.ID && e.TestID != it.ID) {
			continue
		}
		if snapshot != nil || !prod || e.Kind != "match_decision" || e.ProdID != it.ID || e.TestID != it.ID ||
			it.TenantID == "" || e.TenantID != it.TenantID || e.Actor != it.Submitter || e.At == "" ||
			e.Independent.Rule != store.IndependentDDLRule || it.CurrentVersionNo != 1 || e.Independent.Version != it.CurrentVersionNo ||
			e.Independent.Basis != publicationHash(it, it.CurrentVersionNo) || len(e.Independent.Targets) == 0 {
			return nil, nil, errIndependentChanged
		}
		snapshot = e.Independent
	}
	if snapshot != nil && len(links) > 0 {
		return nil, nil, errIndependentChanged
	}
	if prod != (len(links) > 0 || snapshot != nil) {
		return nil, nil, errors.New("生产工单缺少有效提交依据或环境已变化，请重新提交")
	}
	return links, snapshot, nil
}

type ddlExecutionScope struct {
	frozen      map[string]bool
	independent bool
}

func independentScope(saved, current *store.IndependentDDL) (ddlExecutionScope, error) {
	if current == nil || saved == nil || !slices.Equal(saved.Targets, current.Targets) || len(saved.Targets) == 0 {
		return ddlExecutionScope{}, errIndependentChanged
	}
	scope := ddlExecutionScope{frozen: make(map[string]bool), independent: true}
	for _, t := range saved.Targets {
		key := t.Instance + "\x00" + t.Name
		if scope.frozen[key] {
			return ddlExecutionScope{}, errIndependentChanged
		}
		scope.frozen[key] = true
	}
	return scope, nil
}

func (scope ddlExecutionScope) checkShards(instance string, names []string) error {
	if scope.frozen == nil {
		return nil
	}
	for _, name := range names {
		if !scope.frozen[instance+"\x00"+name] {
			if scope.independent {
				return errIndependentChanged
			}
			return errors.New("分库目标已变化，请重新关联测试工单")
		}
	}
	if scope.independent {
		actual := make(map[string]bool, len(names))
		for _, name := range names {
			actual[instance+"\x00"+name] = true
		}
		if len(actual) != len(names) {
			return errIndependentChanged
		}
		for key := range scope.frozen {
			if strings.HasPrefix(key, instance+"\x00") && !actual[key] {
				return errIndependentChanged
			}
		}
	}
	return nil
}
