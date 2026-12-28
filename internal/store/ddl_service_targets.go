package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"
)

type editTarget struct {
	ID       string `json:"id"`
	Owner    string `json:"owner"`
	Instance string `json:"instance"`
	Name     string `json:"name"`
}

func historicalServiceTargets(t ReleaseDDL, trace string, revisions []editTarget) ([]editTarget, error) {
	var cfg struct {
		Sources []struct {
			ID string `json:"instance_id"`
		} `json:"data_sources"`
		IDs   []string `json:"data_source_ids"`
		Shard bool     `json:"shard_db"`
	}
	if strings.HasPrefix(strings.TrimSpace(t.NeedRollback), "{") && json.Unmarshal([]byte(t.NeedRollback), &cfg) != nil {
		return nil, ErrServiceTarget
	}
	cfg.IDs = append(cfg.IDs, t.InstanceID)
	for _, d := range cfg.Sources {
		cfg.IDs = append(cfg.IDs, d.ID)
	}
	ids := uniqueTrimmed(cfg.IDs)
	var result struct {
		Success, Skipped, Compacted bool
		RolledBack                  bool `json:"rolled_back"`
		Failed                      int  `json:"fail_count"`
		Count                       int  `json:"success_count"`
		Stats                       []struct {
			DB     string `json:"db"`
			Failed int    `json:"failed"`
		} `json:"target_stats"`
		Records []struct {
			Instance string `json:"instance_id"`
			Name     string `json:"db"`
			Status   string `json:"status"`
		} `json:"records"`
	}
	if trace != "" && json.Unmarshal([]byte(trace), &result) != nil && len(revisions) == 0 && (cfg.Shard || len(ids) > 1) {
		return nil, ErrServiceTarget
	}
	if result.Skipped || result.RolledBack || result.Failed > 0 {
		return nil, ErrServiceTarget
	}
	byKey := map[[2]string]editTarget{}
	for _, r := range revisions {
		k := [2]string{r.Instance, r.Name}
		if old, ok := byKey[k]; ok && old.ID != r.ID {
			return nil, ErrServiceTarget
		}
		byKey[k] = r
	}
	if len(result.Records) > 0 && !result.Compacted {
		if !result.Success || result.Count > 0 && result.Count != len(result.Records) {
			return nil, ErrServiceTarget
		}
		for _, r := range result.Records {
			if r.Status != "success" {
				return nil, ErrServiceTarget
			}
			if r.Instance == "" && len(ids) == 1 {
				r.Instance = ids[0]
			}
			k := [2]string{r.Instance, r.Name}
			if _, ok := byKey[k]; !ok {
				byKey[k] = editTarget{Instance: r.Instance, Name: r.Name}
			}
		}
	}
	if len(byKey) == 0 && len(ids) == 1 && !cfg.Shard {
		byKey[[2]string{t.InstanceID, t.DBName}] = editTarget{ID: t.DatabaseID, Instance: t.InstanceID, Name: t.DBName}
	}
	out := []editTarget{}
	seen := map[string]bool{}
	for _, r := range byKey {
		if r.Instance == "" || r.Name == "" || !slices.Contains(ids, r.Instance) || (!cfg.Shard && r.Name != t.DBName) {
			return nil, ErrServiceTarget
		}
		if r.Instance == t.InstanceID && r.Name == t.DBName && t.DatabaseID != "" {
			if r.ID != "" && r.ID != t.DatabaseID {
				return nil, ErrServiceTarget
			}
			r.ID = t.DatabaseID
		}
		seen[r.Instance] = true
		out = append(out, r)
	}
	if len(result.Stats) > 0 {
		names := map[string]int{}
		for _, r := range out {
			names[r.Name]++
		}
		for _, stat := range result.Stats {
			if stat.Failed > 0 || names[stat.DB] == 0 {
				return nil, ErrServiceTarget
			}
			names[stat.DB]--
		}
		if len(result.Stats) != len(out) {
			return nil, ErrServiceTarget
		}
	}
	if len(ids) == 0 || len(seen) != len(ids) {
		return nil, ErrServiceTarget
	}
	return out, nil
}

func loadServiceTargets(ctx context.Context, tx *sql.Tx, t ReleaseDDL, trace string) ([]editTarget, error) {
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT COALESCE(database_id,''),instance_id,db_name FROM tbl_db_revisions
 WHERE tenant_id=$1 AND issue_id=$2 AND version_no=$3`, t.TenantID, t.ID, t.CurrentVersionNo)
	if err != nil {
		return nil, err
	}
	var revisions []editTarget
	for rows.Next() {
		var r editTarget
		if err := rows.Scan(&r.ID, &r.Instance, &r.Name); err != nil {
			rows.Close()
			return nil, err
		}
		revisions = append(revisions, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	original, err := historicalServiceTargets(t, trace, revisions)
	if err != nil {
		return nil, err
	}
	return resolveServiceTargets(ctx, tx, original)
}

func resolveServiceTargets(ctx context.Context, tx *sql.Tx, original []editTarget) ([]editTarget, error) {
	raw, err := json.Marshal(original)
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT d.id,owner.id,d.instance_id,d.db_name FROM jsonb_to_recordset($1::jsonb) AS x(id text,instance text,name text)
 JOIN tbl_databases d ON d.instance_id=x.instance AND d.db_name=x.name AND (x.id='' OR d.id=x.id)
 JOIN tbl_instances i ON i.id=d.instance_id
 JOIN tbl_tenants owner ON owner.id=COALESCE(NULLIF(TRIM(d.tenant_id),''),i.tenant_id) AND owner.status=$2
 ORDER BY d.id FOR SHARE OF d,i,owner`, string(raw), TenantStatusActive)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []editTarget{}
	seen := map[[2]string]bool{}
	for rows.Next() {
		var r editTarget
		if err := rows.Scan(&r.ID, &r.Owner, &r.Instance, &r.Name); err != nil {
			return nil, err
		}
		key := [2]string{r.Instance, r.Name}
		if seen[key] {
			return nil, ErrServiceTarget
		}
		seen[key] = true
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) != len(original) {
		return nil, ErrServiceTarget
	}
	return out, nil
}
