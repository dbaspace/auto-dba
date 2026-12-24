package store

import (
	"context"
	"strings"
)

type QueryFavorite struct {
	Version    string `json:"version,omitempty"`
	ID         string `json:"id"`
	TenantID   string `json:"tenant_id,omitempty"`
	UserID     string `json:"user_id"`
	Username   string `json:"username"`
	Name       string `json:"name"`
	DatabaseID string `json:"database_id,omitempty"`
	DBName     string `json:"db_name,omitempty"`
	Env        string `json:"env,omitempty"`
	SQL        string `json:"sql"`
	CreatedAt  string `json:"created_at"`
	UpdatedAt  string `json:"updated_at"`
}

func (d *DB) ensureQueryFavoritesTable() error {
	_, err := d.Exec(`CREATE TABLE IF NOT EXISTS tbl_query_favorites (
		id TEXT PRIMARY KEY,
		user_id TEXT NOT NULL DEFAULT '',
		username TEXT NOT NULL DEFAULT '',
		name TEXT NOT NULL DEFAULT '',
		database_id TEXT NOT NULL DEFAULT '',
		db_name TEXT NOT NULL DEFAULT '',
		sql_text TEXT NOT NULL DEFAULT '',
		created_at TEXT NOT NULL DEFAULT '',
		updated_at TEXT NOT NULL DEFAULT ''
	)`)
	if err != nil {
		return err
	}
	if err := d.ensureColumnIfMissing("tbl_query_favorites", "env", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := d.ensureColumnIfMissing("tbl_query_favorites", "tenant_id", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	_, _ = d.Exec(`CREATE INDEX IF NOT EXISTS idx_query_fav_user ON tbl_query_favorites(username)`)
	_, err = d.Exec(`CREATE INDEX IF NOT EXISTS idx_query_fav_user_tenant ON tbl_query_favorites(username, tenant_id)`)
	return err
}

// 旧客户端和 PAT 仍使用原有返回格式和条数上限，也要排除同名重建的账号。
func (d *DB) ListQueryFavorites(ctx context.Context, owner FavoriteOwner, limit int) ([]QueryFavorite, error) {
	if owner.Username == "" || owner.TenantID == "" || owner.UserID == "" {
		return []QueryFavorite{}, nil
	}
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	rows, err := d.QueryContext(ctx, `SELECT f.id, f.tenant_id, f.user_id, f.username, f.name, f.database_id, f.db_name,
		COALESCE(f.env,''), f.sql_text, f.created_at, f.updated_at
		FROM tbl_query_favorites f JOIN tbl_users u ON u.id=? AND u.username=?
		WHERE f.tenant_id=? AND (f.user_id=u.id OR
			(f.user_id='' AND f.username=u.username AND (f.created_at='' OR f.created_at>=u.created_at)))
		ORDER BY f.updated_at DESC, f.id DESC LIMIT ?`, owner.UserID, owner.Username, owner.TenantID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []QueryFavorite
	for rows.Next() {
		var it QueryFavorite
		if err := rows.Scan(&it.ID, &it.TenantID, &it.UserID, &it.Username, &it.Name, &it.DatabaseID, &it.DBName, &it.Env, &it.SQL, &it.CreatedAt, &it.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	if out == nil {
		out = []QueryFavorite{}
	}
	return out, rows.Err()
}

func (d *DB) ListMyQueryAudits(username, tenantID string, pageSize int) ([]QueryAudit, error) {
	username = strings.TrimSpace(username)
	tenantID = strings.TrimSpace(tenantID)
	if username == "" || tenantID == "" {
		return []QueryAudit{}, nil
	}
	if pageSize <= 0 || pageSize > 100 {
		pageSize = 50
	}
	rows, err := d.Query(`SELECT id, kind, user_id, username, display_name, ip, user_agent,
		instance_id, instance_name, db_type, target, statement,
		success, message, row_count, elapsed_ms, created_at
		FROM tbl_query_audits WHERE username=? AND kind='db' AND tenant_id=? ORDER BY created_at DESC LIMIT ?`, username, tenantID, pageSize)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []QueryAudit{}
	for rows.Next() {
		var it QueryAudit
		var success int
		if err := rows.Scan(&it.ID, &it.Kind, &it.UserID, &it.Username, &it.DisplayName, &it.IP, &it.UserAgent,
			&it.InstanceID, &it.InstanceName, &it.DBType, &it.Target, &it.Statement,
			&success, &it.Message, &it.RowCount, &it.ElapsedMS, &it.CreatedAt); err != nil {
			return nil, err
		}
		it.Success = success != 0
		out = append(out, it)
	}
	return out, rows.Err()
}

// BackfillQueryFavoriteDatabaseIDs 给旧收藏补上唯一匹配的已登记库 id。同名多条且环境对不上时跳过。
func (d *DB) BackfillQueryFavoriteDatabaseIDs() (int, error) {
	rows, err := d.Query(`SELECT id, COALESCE(database_id,''), COALESCE(db_name,''), COALESCE(env,'') FROM tbl_query_favorites`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	type favRow struct {
		id, databaseID, dbName, env string
	}
	var pending []favRow
	for rows.Next() {
		var row favRow
		if err := rows.Scan(&row.id, &row.databaseID, &row.dbName, &row.env); err != nil {
			return 0, err
		}
		if strings.TrimSpace(row.databaseID) == "" && strings.TrimSpace(row.dbName) != "" {
			pending = append(pending, row)
		}
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	n := 0
	for _, row := range pending {
		matches, err := d.listCatalogRows(` FROM tbl_databases d
			JOIN tbl_instances i ON i.id = d.instance_id
			WHERE d.db_name=?`, strings.TrimSpace(row.dbName))
		if err != nil {
			return n, err
		}
		wantEnv := strings.TrimSpace(row.env)
		var hit *catalogRow
		for i := range matches {
			env := catalogTag(matches[i].db.Tags, "idc")
			if env == "" {
				env = strings.TrimSpace(matches[i].inst.IDC)
			}
			if wantEnv != "" && env != wantEnv {
				continue
			}
			if hit != nil {
				hit = nil
				break
			}
			hit = &matches[i]
		}
		if hit == nil {
			continue
		}
		if _, err := d.Exec(`UPDATE tbl_query_favorites SET database_id=? WHERE id=? AND COALESCE(database_id,'')=''`, hit.db.ID, row.id); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// BackfillQueryFavoriteTenantIDs 用已登记库的租户回填空的收藏租户。对不上库的旧收藏保持空，列表不再返回。
func (d *DB) BackfillQueryFavoriteTenantIDs() (int, error) {
	res, err := d.Exec(`UPDATE tbl_query_favorites AS f
		SET tenant_id = d.tenant_id
		FROM tbl_databases AS d
		WHERE COALESCE(f.tenant_id, '') = ''
		  AND f.database_id <> ''
		  AND f.database_id = d.id
		  AND TRIM(COALESCE(d.tenant_id, '')) <> ''`)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

func (d *DB) backfillQueryFavoriteScope() error {
	if _, err := d.BackfillQueryFavoriteDatabaseIDs(); err != nil {
		return err
	}
	_, err := d.BackfillQueryFavoriteTenantIDs()
	return err
}

func catalogTag(tags []string, key string) string {
	for _, raw := range tags {
		i := strings.Index(raw, "=")
		if i <= 0 {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(raw[:i]), key) {
			return strings.TrimSpace(raw[i+1:])
		}
	}
	return ""
}
