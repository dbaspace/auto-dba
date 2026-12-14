package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	ArgCloudAPIQPS           = "cloud_api_qps"
	ArgCloudPgApprovers      = "cloud_pg_approvers"
	ArgCloudSlowlogRetention = "cloud_slowlog_retention_days"
)

func (d *DB) ensureCloudSchema() error {
	if err := d.renameLegacyCloudPGTables(); err != nil {
		return err
	}
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS tbl_cloud_accounts (
			id TEXT PRIMARY KEY,
			tenant_id TEXT NOT NULL DEFAULT '',
			vendor TEXT NOT NULL,
			name TEXT NOT NULL,
			regions TEXT NOT NULL DEFAULT '[]',
			platform_region_ids TEXT NOT NULL DEFAULT '[]',
			env_ids TEXT NOT NULL DEFAULT '[]',
			sync_engines TEXT NOT NULL DEFAULT '[]',
			enabled INTEGER NOT NULL DEFAULT 1,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS uq_cloud_accounts_name ON tbl_cloud_accounts(tenant_id, vendor, name)`,
		`CREATE TABLE IF NOT EXISTS tbl_cloud_account_keys (
			id TEXT PRIMARY KEY,
			account_id TEXT NOT NULL,
			role TEXT NOT NULL,
			secret_id TEXT NOT NULL DEFAULT '',
			secret_key_enc TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL
		)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS uq_cloud_account_keys ON tbl_cloud_account_keys(account_id, role)`,
		`CREATE TABLE IF NOT EXISTS tbl_cloud_account_users (
			account_id TEXT NOT NULL,
			user_id TEXT NOT NULL,
			created_at TEXT NOT NULL,
			PRIMARY KEY (account_id, user_id)
		)`,
		`CREATE TABLE IF NOT EXISTS tbl_cloud_instances (
			id TEXT PRIMARY KEY,
			tenant_id TEXT NOT NULL DEFAULT '',
			vendor TEXT NOT NULL,
			engine TEXT NOT NULL DEFAULT 'postgres',
			account_id TEXT NOT NULL,
			cloud_instance_id TEXT NOT NULL,
			name TEXT NOT NULL DEFAULT '',
			region TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT '',
			cpu INTEGER NOT NULL DEFAULT 0,
			memory_mb INTEGER NOT NULL DEFAULT 0,
			disk_gb INTEGER NOT NULL DEFAULT 0,
			disk_used_gb INTEGER NOT NULL DEFAULT 0,
			version TEXT NOT NULL DEFAULT '',
			zone TEXT NOT NULL DEFAULT '',
			pay_type TEXT NOT NULL DEFAULT '',
			expire_at TEXT NOT NULL DEFAULT '',
			instance_id TEXT NOT NULL DEFAULT '',
			reconcile TEXT NOT NULL DEFAULT '',
			extras TEXT NOT NULL DEFAULT '{}',
			synced_at TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL
		)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS uq_cloud_inst ON tbl_cloud_instances(vendor, account_id, engine, cloud_instance_id)`,
		`CREATE TABLE IF NOT EXISTS tbl_cloud_policies (
			id TEXT PRIMARY KEY,
			tenant_id TEXT NOT NULL DEFAULT '',
			account_id TEXT NOT NULL DEFAULT '',
			cloud_instance_id TEXT NOT NULL DEFAULT '',
			instance_id TEXT NOT NULL DEFAULT '',
			enabled INTEGER NOT NULL DEFAULT 0,
			severity TEXT NOT NULL DEFAULT '',
			rule_keyword TEXT NOT NULL DEFAULT '',
			action TEXT NOT NULL DEFAULT '',
			spec_cap_cpu INTEGER NOT NULL DEFAULT 0,
			spec_cap_memory INTEGER NOT NULL DEFAULT 0,
			disk_step_gb INTEGER NOT NULL DEFAULT 10,
			cooldown_min INTEGER NOT NULL DEFAULT 30,
			daily_max INTEGER NOT NULL DEFAULT 1,
			maint_window TEXT NOT NULL DEFAULT '',
			mode TEXT NOT NULL DEFAULT 'ticket',
			updated_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS tbl_cloud_sync_cursors (
			id TEXT PRIMARY KEY,
			tenant_id TEXT NOT NULL DEFAULT '',
			vendor TEXT NOT NULL,
			engine TEXT NOT NULL,
			account_id TEXT NOT NULL,
			cloud_instance_id TEXT NOT NULL,
			data_type TEXT NOT NULL,
			cursor_at TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT '',
			error TEXT NOT NULL DEFAULT '',
			last_count INTEGER NOT NULL DEFAULT 0,
			fail_count INTEGER NOT NULL DEFAULT 0,
			updated_at TEXT NOT NULL
		)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS uq_cloud_cursor ON tbl_cloud_sync_cursors(vendor, engine, account_id, cloud_instance_id, data_type)`,
		`ALTER TABLE tbl_cloud_sync_cursors ADD COLUMN IF NOT EXISTS gap_from TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE tbl_cloud_sync_cursors ADD COLUMN IF NOT EXISTS gap_to TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE tbl_cloud_sync_cursors ADD COLUMN IF NOT EXISTS produced_at TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE tbl_cloud_sync_cursors ADD COLUMN IF NOT EXISTS ingested_at TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE tbl_cloud_sync_cursors ADD COLUMN IF NOT EXISTS ingested_count INTEGER NOT NULL DEFAULT 0`,
		`CREATE TABLE IF NOT EXISTS tbl_cloud_slow_logs (
			id TEXT PRIMARY KEY,
			tenant_id TEXT NOT NULL DEFAULT '',
			vendor TEXT NOT NULL,
			engine TEXT NOT NULL,
			account_id TEXT NOT NULL DEFAULT '',
			cloud_instance_id TEXT NOT NULL,
			log_time TEXT NOT NULL,
			db_name TEXT NOT NULL DEFAULT '',
			db_user TEXT NOT NULL DEFAULT '',
			client TEXT NOT NULL DEFAULT '',
			duration_ms INTEGER NOT NULL DEFAULT 0,
			sql_text TEXT NOT NULL DEFAULT '',
			fingerprint TEXT NOT NULL,
			raw_json TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL
		)`,
		`ALTER TABLE tbl_cloud_slow_logs ADD COLUMN IF NOT EXISTS dedupe_key TEXT NOT NULL DEFAULT ''`,
		`DROP INDEX IF EXISTS uq_cloud_slow`,
		`CREATE UNIQUE INDEX IF NOT EXISTS uq_cloud_slow_dedupe ON tbl_cloud_slow_logs(vendor, engine, cloud_instance_id, dedupe_key) WHERE dedupe_key <> ''`,
		`CREATE INDEX IF NOT EXISTS idx_cloud_slow_time ON tbl_cloud_slow_logs(cloud_instance_id, log_time)`,
		`CREATE TABLE IF NOT EXISTS tbl_cloud_events (
			id TEXT PRIMARY KEY,
			tenant_id TEXT NOT NULL DEFAULT '',
			vendor TEXT NOT NULL,
			account_id TEXT NOT NULL,
			cloud_instance_id TEXT NOT NULL,
			event_type TEXT NOT NULL,
			message TEXT NOT NULL DEFAULT '',
			event_at TEXT NOT NULL,
			created_at TEXT NOT NULL
		)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS uq_cloud_event ON tbl_cloud_events(vendor, account_id, cloud_instance_id, event_type, event_at)`,
		`CREATE TABLE IF NOT EXISTS tbl_cloud_slow_reports (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL DEFAULT '',
			enabled INTEGER NOT NULL DEFAULT 0,
			env_ids TEXT NOT NULL DEFAULT '[]',
			tenant_id TEXT NOT NULL DEFAULT '',
			instance_ids TEXT NOT NULL DEFAULT '[]',
			db_names TEXT NOT NULL DEFAULT '[]',
			cron_expr TEXT NOT NULL DEFAULT '0 9 * * 1',
			recipients TEXT NOT NULL DEFAULT '',
			top_n INTEGER NOT NULL DEFAULT 20,
			last_sent_at TEXT NOT NULL DEFAULT '',
			last_fire_key TEXT NOT NULL DEFAULT '',
			last_error TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS tbl_cloud_slow_report_mails (
			id TEXT PRIMARY KEY,
			report_id TEXT NOT NULL DEFAULT '',
			sent_at TEXT NOT NULL DEFAULT '',
			trigger_kind TEXT NOT NULL DEFAULT '',
			env_label TEXT NOT NULL DEFAULT '',
			tenant_label TEXT NOT NULL DEFAULT '',
			recipients TEXT NOT NULL DEFAULT '',
			subject TEXT NOT NULL DEFAULT '',
			html TEXT NOT NULL DEFAULT '',
			ok INTEGER NOT NULL DEFAULT 0,
			error TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS idx_slow_report_mails_sent ON tbl_cloud_slow_report_mails(sent_at)`,
	}
	for _, s := range stmts {
		if _, err := d.Exec(s); err != nil {
			return err
		}
	}
	if err := d.ensureInstanceCloudAccountColumn(); err != nil {
		return err
	}
	if err := d.ensureCloudAccountPlatformBindings(); err != nil {
		return err
	}
	if err := d.ensureCloudResourceEngineColumn(); err != nil {
		return err
	}
	return d.ensureCloudGlobalArgs()
}

func (d *DB) ensureCloudAccountPlatformBindings() error {
	if err := d.ensureColumnIfMissing("tbl_cloud_accounts", "platform_region_ids", "TEXT NOT NULL DEFAULT '[]'"); err != nil {
		return err
	}
	if err := d.ensureColumnIfMissing("tbl_cloud_accounts", "env_ids", "TEXT NOT NULL DEFAULT '[]'"); err != nil {
		return err
	}
	return d.ensureColumnIfMissing("tbl_cloud_accounts", "sync_engines", "TEXT NOT NULL DEFAULT '[]'")
}

// renameLegacyCloudPGTables 去掉历史表名中的 pg 前缀（多引擎共用）。
func (d *DB) renameLegacyCloudPGTables() error {
	renames := [][2]string{
		{"tbl_cloud_pg_instances", "tbl_cloud_instances"},
		{"tbl_cloud_pg_policies", "tbl_cloud_policies"},
		{"tbl_cloud_pg_events", "tbl_cloud_events"},
	}
	for _, r := range renames {
		oldOK, err := d.tableExistsPublic(r[0])
		if err != nil {
			return err
		}
		newOK, err := d.tableExistsPublic(r[1])
		if err != nil {
			return err
		}
		if oldOK && !newOK {
			if _, err := d.Exec(fmt.Sprintf(`ALTER TABLE %s RENAME TO %s`, r[0], r[1])); err != nil {
				return err
			}
		}
	}
	_, _ = d.Exec(`ALTER INDEX IF EXISTS uq_cloud_pg_inst RENAME TO uq_cloud_inst`)
	return nil
}

func (d *DB) ensureCloudResourceEngineColumn() error {
	var n int
	err := d.db.QueryRow(`
		SELECT COUNT(1) FROM information_schema.columns
		WHERE table_name = 'tbl_cloud_instances' AND column_name = 'engine'
	`).Scan(&n)
	if err != nil {
		return err
	}
	if n == 0 {
		if _, err := d.db.Exec(`ALTER TABLE tbl_cloud_instances ADD COLUMN engine TEXT NOT NULL DEFAULT 'postgres'`); err != nil {
			return err
		}
	}
	if _, err := d.db.Exec(`UPDATE tbl_cloud_instances SET engine='postgres' WHERE COALESCE(engine,'')=''`); err != nil {
		return err
	}
	_, _ = d.db.Exec(`DROP INDEX IF EXISTS uq_cloud_pg_inst`)
	_, _ = d.db.Exec(`DROP INDEX IF EXISTS uq_cloud_inst`)
	_, err = d.db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS uq_cloud_inst ON tbl_cloud_instances(vendor, account_id, engine, cloud_instance_id)`)
	return err
}

func (d *DB) ensureInstanceCloudAccountColumn() error {
	var n int
	err := d.db.QueryRow(`
		SELECT COUNT(1) FROM information_schema.columns
		WHERE table_name = 'tbl_instances' AND column_name = 'cloud_account_id'
	`).Scan(&n)
	if err != nil {
		return err
	}
	if n == 0 {
		if _, err := d.db.Exec(`ALTER TABLE tbl_instances ADD COLUMN cloud_account_id TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	return nil
}

func (d *DB) ensureCloudGlobalArgs() error {
	defaults := []struct{ key, value, desc string }{
		{ArgCloudAPIQPS, "5", "每个云账号每秒最多调用次数"},
		{ArgCloudPgApprovers, "admin", "未关联平台实例的云资源工单审批人"},
		{ArgCloudSlowlogRetention, "15", "云慢日志在本库保留天数"},
	}
	for _, it := range defaults {
		var n int
		if err := d.QueryRow(`SELECT COUNT(1) FROM tbl_global_args WHERE key=?`, it.key).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			if err := d.CreateGlobalArg(it.key, it.value, it.desc); err != nil {
				return err
			}
		}
	}
	return nil
}

type CloudAccount struct {
	ID                string   `json:"id"`
	TenantID          string   `json:"tenant_id"`
	Vendor            string   `json:"vendor"`
	Name              string   `json:"name"`
	Regions           []string `json:"regions"`             // 云厂商地域，如 ap-beijing
	PlatformRegionIDs []string `json:"platform_region_ids"` // 本平台区域 id
	EnvIDs            []string `json:"env_ids"`             // 本平台环境 id
	SyncEngines       []string `json:"sync_engines"`        // 定时同步的引擎；空则不参与定时任务
	Enabled           bool     `json:"enabled"`
	HasRead           bool     `json:"has_readonly"`
	HasOperate        bool     `json:"has_operate"`
	SecretID          string   `json:"secret_id,omitempty"`
	UserIDs           []string `json:"user_ids,omitempty"`
	CreatedAt         string   `json:"created_at"`
	UpdatedAt         string   `json:"updated_at"`
}

type CloudAccountKey struct {
	AccountID    string
	Role         string
	SecretID     string
	SecretKeyEnc string
}

func (d *DB) CreateCloudAccount(a *CloudAccount) error {
	now := time.Now().UTC().Format(time.RFC3339)
	if a.ID == "" {
		a.ID = uuid.NewString()
	}
	a.Vendor = strings.ToLower(strings.TrimSpace(a.Vendor))
	a.Name = strings.TrimSpace(a.Name)
	if a.Name == "" || a.Vendor == "" {
		return fmt.Errorf("厂商和名称必填")
	}
	a.CreatedAt, a.UpdatedAt = now, now
	a.Enabled = true
	if a.Regions == nil {
		a.Regions = []string{}
	}
	if a.PlatformRegionIDs == nil {
		a.PlatformRegionIDs = []string{}
	}
	if a.EnvIDs == nil {
		a.EnvIDs = []string{}
	}
	a.SyncEngines = normalizeSyncEngines(a.SyncEngines)
	_, err := d.Exec(`INSERT INTO tbl_cloud_accounts(id, tenant_id, vendor, name, regions, platform_region_ids, env_ids, sync_engines, enabled, created_at, updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
		a.ID, a.TenantID, a.Vendor, a.Name, encodeJSON(a.Regions), encodeJSON(a.PlatformRegionIDs), encodeJSON(a.EnvIDs), encodeJSON(a.SyncEngines), 1, a.CreatedAt, a.UpdatedAt)
	return err
}

// UpdateCloudAccount 更新名称、云地域、平台区域/环境、启用状态；厂商创建后不可改，避免密钥与实例绑定错位。
func (d *DB) UpdateCloudAccount(a *CloudAccount) error {
	a.Name = strings.TrimSpace(a.Name)
	if a.ID == "" || a.Name == "" {
		return fmt.Errorf("名称必填")
	}
	if a.Regions == nil {
		a.Regions = []string{}
	}
	if a.PlatformRegionIDs == nil {
		a.PlatformRegionIDs = []string{}
	}
	if a.EnvIDs == nil {
		a.EnvIDs = []string{}
	}
	a.SyncEngines = normalizeSyncEngines(a.SyncEngines)
	enabled := 0
	if a.Enabled {
		enabled = 1
	}
	a.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	res, err := d.Exec(`UPDATE tbl_cloud_accounts SET name=?, regions=?, platform_region_ids=?, env_ids=?, sync_engines=?, enabled=?, updated_at=? WHERE id=?`,
		a.Name, encodeJSON(a.Regions), encodeJSON(a.PlatformRegionIDs), encodeJSON(a.EnvIDs), encodeJSON(a.SyncEngines), enabled, a.UpdatedAt, a.ID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("云账号不存在")
	}
	return nil
}

func (d *DB) ListCloudAccounts(tenantID string, onlyEnabled bool) ([]CloudAccount, error) {
	q := `SELECT id, tenant_id, vendor, name, regions, COALESCE(platform_region_ids,'[]'), COALESCE(env_ids,'[]'), COALESCE(sync_engines,'[]'), enabled, created_at, updated_at FROM tbl_cloud_accounts WHERE 1=1`
	var args []any
	if strings.TrimSpace(tenantID) != "" {
		q += ` AND tenant_id=?`
		args = append(args, tenantID)
	}
	if onlyEnabled {
		q += ` AND enabled=1`
	}
	q += ` ORDER BY vendor, name`
	rows, err := d.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CloudAccount
	for rows.Next() {
		a, err := scanCloudAccount(rows)
		if err != nil {
			return nil, err
		}
		d.fillCloudAccount(&a)
		out = append(out, a)
	}
	return out, rows.Err()
}

func scanCloudAccount(sc interface{ Scan(...any) error }) (CloudAccount, error) {
	var a CloudAccount
	var regions, platformRegions, envIDs, syncEngines string
	var enabled int
	err := sc.Scan(&a.ID, &a.TenantID, &a.Vendor, &a.Name, &regions, &platformRegions, &envIDs, &syncEngines, &enabled, &a.CreatedAt, &a.UpdatedAt)
	if err != nil {
		return a, err
	}
	a.Enabled = enabled != 0
	_ = json.Unmarshal([]byte(regions), &a.Regions)
	_ = json.Unmarshal([]byte(platformRegions), &a.PlatformRegionIDs)
	_ = json.Unmarshal([]byte(envIDs), &a.EnvIDs)
	_ = json.Unmarshal([]byte(syncEngines), &a.SyncEngines)
	if a.Regions == nil {
		a.Regions = []string{}
	}
	if a.PlatformRegionIDs == nil {
		a.PlatformRegionIDs = []string{}
	}
	if a.EnvIDs == nil {
		a.EnvIDs = []string{}
	}
	a.SyncEngines = normalizeSyncEngines(a.SyncEngines)
	return a, nil
}

func normalizeSyncEngines(in []string) []string {
	allow := map[string]bool{"postgres": true, "mysql": true, "redis": true, "kafka": true, "host": true}
	var out []string
	seen := map[string]bool{}
	for _, e := range in {
		e = strings.TrimSpace(e)
		if !allow[e] || seen[e] {
			continue
		}
		seen[e] = true
		out = append(out, e)
	}
	if out == nil {
		out = []string{}
	}
	return out
}

func (d *DB) fillCloudAccount(a *CloudAccount) {
	rows, err := d.Query(`SELECT role, secret_id FROM tbl_cloud_account_keys WHERE account_id=?`, a.ID)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var role, sid string
			if rows.Scan(&role, &sid) == nil {
				if role == "readonly" {
					a.HasRead = sid != ""
					a.SecretID = sid
				}
				if role == "operate" {
					a.HasOperate = true
				}
			}
		}
	}
	urows, err := d.Query(`SELECT user_id FROM tbl_cloud_account_users WHERE account_id=?`, a.ID)
	if err == nil {
		defer urows.Close()
		for urows.Next() {
			var id string
			if urows.Scan(&id) == nil {
				a.UserIDs = append(a.UserIDs, id)
			}
		}
	}
}

func (d *DB) GetCloudAccount(id string) (*CloudAccount, error) {
	row := d.QueryRow(`SELECT id, tenant_id, vendor, name, regions, COALESCE(platform_region_ids,'[]'), COALESCE(env_ids,'[]'), COALESCE(sync_engines,'[]'), enabled, created_at, updated_at FROM tbl_cloud_accounts WHERE id=?`, id)
	a, err := scanCloudAccount(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	d.fillCloudAccount(&a)
	return &a, nil
}

func (d *DB) SaveCloudAccountKey(accountID, role, secretID, secretEnc string) error {
	role = strings.TrimSpace(role)
	if role != "readonly" && role != "operate" {
		return fmt.Errorf("密钥角色只能是 readonly 或 operate")
	}
	now := time.Now().UTC().Format(time.RFC3339)
	var id string
	err := d.QueryRow(`SELECT id FROM tbl_cloud_account_keys WHERE account_id=? AND role=?`, accountID, role).Scan(&id)
	if err == sql.ErrNoRows {
		_, err = d.Exec(`INSERT INTO tbl_cloud_account_keys(id, account_id, role, secret_id, secret_key_enc, updated_at) VALUES(?,?,?,?,?,?)`,
			uuid.NewString(), accountID, role, secretID, secretEnc, now)
		return err
	}
	if err != nil {
		return err
	}
	_, err = d.Exec(`UPDATE tbl_cloud_account_keys SET secret_id=?, secret_key_enc=?, updated_at=? WHERE id=?`, secretID, secretEnc, now, id)
	return err
}

func (d *DB) CloudAccountKey(accountID, role string) (*CloudAccountKey, error) {
	k := &CloudAccountKey{}
	err := d.QueryRow(`SELECT account_id, role, secret_id, secret_key_enc FROM tbl_cloud_account_keys WHERE account_id=? AND role=?`, accountID, role).
		Scan(&k.AccountID, &k.Role, &k.SecretID, &k.SecretKeyEnc)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return k, nil
}

func (d *DB) SetCloudAccountUsers(accountID string, userIDs []string) error {
	if _, err := d.Exec(`DELETE FROM tbl_cloud_account_users WHERE account_id=?`, accountID); err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	seen := map[string]bool{}
	for _, id := range userIDs {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		if _, err := d.Exec(`INSERT INTO tbl_cloud_account_users(account_id, user_id, created_at) VALUES(?,?,?)`, accountID, id, now); err != nil {
			return err
		}
	}
	return nil
}

func (d *DB) UserBoundToCloudAccount(accountID, userID string) (bool, error) {
	var n int
	err := d.QueryRow(`SELECT COUNT(1) FROM tbl_cloud_account_users WHERE account_id=? AND user_id=?`, accountID, userID).Scan(&n)
	return n > 0, err
}

func (d *DB) FindCloudAccountByName(tenantID, vendor, name string) (*CloudAccount, error) {
	row := d.QueryRow(`SELECT id, tenant_id, vendor, name, regions, COALESCE(platform_region_ids,'[]'), COALESCE(env_ids,'[]'), COALESCE(sync_engines,'[]'), enabled, created_at, updated_at FROM tbl_cloud_accounts WHERE tenant_id=? AND vendor=? AND name=?`,
		tenantID, vendor, name)
	a, err := scanCloudAccount(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &a, nil
}

type CloudInstance struct {
	ID            string `json:"id"`
	TenantID      string `json:"tenant_id"`
	Vendor        string `json:"vendor"`
	Engine        string `json:"engine"`
	AccountID     string `json:"account_id"`
	AccountName   string `json:"account_name,omitempty"`
	CloudID       string `json:"cloud_instance_id"`
	Name          string `json:"name"`
	Region        string `json:"region"`
	Status        string `json:"status"`
	CPU           int    `json:"cpu"`
	MemoryMB      int    `json:"memory_mb"`
	DiskGB        int    `json:"disk_gb"`
	DiskUsedGB    int    `json:"disk_used_gb"`
	DiskUsedMB    *int   `json:"disk_used_mb,omitempty"`
	Version       string `json:"version"`
	Zone          string `json:"zone"`
	PayType       string `json:"pay_type"`
	ExpireAt      string `json:"expire_at"`
	InstanceID    string `json:"instance_id"`
	InstanceName  string `json:"instance_name,omitempty"`
	Reconcile     string `json:"reconcile"`
	ReconcileNote string `json:"reconcile_note,omitempty"`
	Intranet      string `json:"intranet,omitempty"`
	Port          int    `json:"port,omitempty"`
	// SystemDiskGB/SystemDiskType、DataDisks 从云主机原始返回解析，不入库。
	SystemDiskGB        int             `json:"system_disk_gb,omitempty"`
	SystemDiskType      string          `json:"system_disk_type,omitempty"`
	DataDisks           []CloudDataDisk `json:"data_disks,omitempty"`
	KafkaTopicLimit     int             `json:"kafka_topic_limit,omitempty"`
	KafkaTopicUsed      int             `json:"kafka_topic_used,omitempty"`
	KafkaPartitionLimit int             `json:"kafka_partition_limit,omitempty"`
	KafkaPartitionUsed  int             `json:"kafka_partition_used,omitempty"`
	KafkaInstanceType   string          `json:"kafka_instance_type,omitempty"`
	Extras              map[string]any  `json:"extras,omitempty"`
	SyncedAt            string          `json:"synced_at"`
}

// CloudDataDisk 是列表上的一块数据盘，不入库。
type CloudDataDisk struct {
	GB   int    `json:"gb"`
	Type string `json:"type,omitempty"`
}

func (d *DB) UpsertCloudInstance(it *CloudInstance) error {
	now := time.Now().UTC().Format(time.RFC3339)
	if it.SyncedAt == "" {
		it.SyncedAt = now
	}
	if strings.TrimSpace(it.Engine) == "" {
		it.Engine = "postgres"
	}
	var id string
	err := d.QueryRow(`SELECT id FROM tbl_cloud_instances WHERE vendor=? AND account_id=? AND engine=? AND cloud_instance_id=?`,
		it.Vendor, it.AccountID, it.Engine, it.CloudID).Scan(&id)
	extra := encodeJSON(it.Extras)
	if err == sql.ErrNoRows {
		it.ID = uuid.NewString()
		_, err = d.Exec(`INSERT INTO tbl_cloud_instances(id, tenant_id, vendor, engine, account_id, cloud_instance_id, name, region, status, cpu, memory_mb, disk_gb, disk_used_gb, version, zone, pay_type, expire_at, instance_id, reconcile, extras, synced_at, updated_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			it.ID, it.TenantID, it.Vendor, it.Engine, it.AccountID, it.CloudID, it.Name, it.Region, it.Status, it.CPU, it.MemoryMB, it.DiskGB, it.DiskUsedGB,
			it.Version, it.Zone, it.PayType, it.ExpireAt, it.InstanceID, it.Reconcile, extra, it.SyncedAt, now)
		return err
	}
	if err != nil {
		return err
	}
	it.ID = id
	_, err = d.Exec(`UPDATE tbl_cloud_instances SET name=?, region=?, status=?, cpu=?, memory_mb=?, disk_gb=?, disk_used_gb=?, version=?, zone=?, pay_type=?, expire_at=?, instance_id=?, reconcile=?, extras=?, synced_at=?, updated_at=? WHERE id=?`,
		it.Name, it.Region, it.Status, it.CPU, it.MemoryMB, it.DiskGB, it.DiskUsedGB, it.Version, it.Zone, it.PayType, it.ExpireAt, it.InstanceID, it.Reconcile, extra, it.SyncedAt, now, id)
	return err
}

func (d *DB) ListCloudInstances(tenantID, reconcile string) ([]CloudInstance, error) {
	return d.ListCloudResources(tenantID, "", reconcile)
}

func (d *DB) ListCloudResources(tenantID, engine, reconcile string) ([]CloudInstance, error) {
	q := `SELECT id, tenant_id, vendor, COALESCE(engine,'postgres'), account_id, cloud_instance_id, name, region, status, cpu, memory_mb, disk_gb, disk_used_gb, version, zone, pay_type, expire_at, instance_id, reconcile, synced_at FROM tbl_cloud_instances WHERE 1=1`
	var args []any
	if tenantID != "" {
		q += ` AND tenant_id=?`
		args = append(args, tenantID)
	}
	if engine != "" {
		q += ` AND COALESCE(engine,'postgres')=?`
		args = append(args, engine)
	}
	if reconcile != "" {
		q += ` AND reconcile=?`
		args = append(args, reconcile)
	}
	q += ` ORDER BY synced_at DESC`
	rows, err := d.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CloudInstance
	for rows.Next() {
		var it CloudInstance
		if err := rows.Scan(&it.ID, &it.TenantID, &it.Vendor, &it.Engine, &it.AccountID, &it.CloudID, &it.Name, &it.Region, &it.Status, &it.CPU, &it.MemoryMB, &it.DiskGB, &it.DiskUsedGB, &it.Version, &it.Zone, &it.PayType, &it.ExpireAt, &it.InstanceID, &it.Reconcile, &it.SyncedAt); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// ListCloudResourcesForPage 云资源页列表。多读原始返回，调用方解析内网地址后应清掉 Extras 再响应。
func (d *DB) ListCloudResourcesForPage(tenantID, engine, reconcile string) ([]CloudInstance, error) {
	q := `SELECT id, tenant_id, vendor, COALESCE(engine,'postgres'), account_id, cloud_instance_id, name, region, status, cpu, memory_mb, disk_gb, disk_used_gb, version, zone, pay_type, expire_at, instance_id, reconcile, extras, synced_at FROM tbl_cloud_instances WHERE 1=1`
	var args []any
	if tenantID != "" {
		q += ` AND tenant_id=?`
		args = append(args, tenantID)
	}
	if engine != "" {
		q += ` AND COALESCE(engine,'postgres')=?`
		args = append(args, engine)
	}
	if reconcile != "" {
		q += ` AND reconcile=?`
		args = append(args, reconcile)
	}
	q += ` ORDER BY synced_at DESC`
	rows, err := d.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CloudInstance
	for rows.Next() {
		var it CloudInstance
		var extra string
		if err := rows.Scan(&it.ID, &it.TenantID, &it.Vendor, &it.Engine, &it.AccountID, &it.CloudID, &it.Name, &it.Region, &it.Status, &it.CPU, &it.MemoryMB, &it.DiskGB, &it.DiskUsedGB, &it.Version, &it.Zone, &it.PayType, &it.ExpireAt, &it.InstanceID, &it.Reconcile, &extra, &it.SyncedAt); err != nil {
			return nil, err
		}
		it.Extras = decodeAnyMap(extra)
		out = append(out, it)
	}
	return out, rows.Err()
}

func (d *DB) MarkMissingCloudPostgres(accountID string, seen []string) error {
	return d.MarkMissingCloudResources(accountID, "postgres", seen)
}

func (d *DB) MarkMissingCloudResources(accountID, engine string, seen []string) error {
	return d.markMissingCloudResources(accountID, engine, nil, seen, false)
}

// MarkMissingCloudResourcesInRegions 只把本次拉成功的地域里、未出现在清单中的实例标为 missing。
func (d *DB) MarkMissingCloudResourcesInRegions(accountID, engine string, regions, seen []string) error {
	return d.markMissingCloudResources(accountID, engine, regions, seen, true)
}

func (d *DB) markMissingCloudResources(accountID, engine string, regions, seen []string, limitRegions bool) error {
	if engine == "" {
		engine = "postgres"
	}
	if limitRegions && len(regions) == 0 {
		return nil
	}
	rows, err := d.Query(`SELECT id, cloud_instance_id, region FROM tbl_cloud_instances WHERE account_id=? AND COALESCE(engine,'postgres')=?`, accountID, engine)
	if err != nil {
		return err
	}
	defer rows.Close()
	var have []cloudInstanceRef
	for rows.Next() {
		var row cloudInstanceRef
		if rows.Scan(&row.ID, &row.CloudID, &row.Region) == nil {
			have = append(have, row)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	for _, id := range missingCloudInstanceIDs(have, regions, seen, limitRegions) {
		if _, err := d.Exec(`UPDATE tbl_cloud_instances SET reconcile='missing', updated_at=? WHERE id=?`, now, id); err != nil {
			return err
		}
	}
	return nil
}

type cloudInstanceRef struct {
	ID, CloudID, Region string
}

func missingCloudInstanceIDs(rows []cloudInstanceRef, regions, seen []string, limitRegions bool) []string {
	okRegion := map[string]bool{}
	for _, region := range regions {
		okRegion[region] = true
	}
	have := map[string]bool{}
	for _, id := range seen {
		have[id] = true
	}
	var missing []string
	for _, row := range rows {
		if limitRegions && !okRegion[row.Region] {
			continue
		}
		if !have[row.CloudID] {
			missing = append(missing, row.ID)
		}
	}
	return missing
}

func decodeAnyMap(s string) map[string]any {
	s = strings.TrimSpace(s)
	if s == "" || s == "null" {
		return nil
	}
	var m map[string]any
	if json.Unmarshal([]byte(s), &m) != nil {
		return nil
	}
	return m
}

func (d *DB) GetCloudResource(id string) (*CloudInstance, error) {
	row := d.QueryRow(`SELECT id, tenant_id, vendor, COALESCE(engine,'postgres'), account_id, cloud_instance_id, name, region, status, cpu, memory_mb, disk_gb, disk_used_gb, version, zone, pay_type, expire_at, instance_id, reconcile, extras, synced_at FROM tbl_cloud_instances WHERE id=?`, id)
	var it CloudInstance
	var extra string
	err := row.Scan(&it.ID, &it.TenantID, &it.Vendor, &it.Engine, &it.AccountID, &it.CloudID, &it.Name, &it.Region, &it.Status, &it.CPU, &it.MemoryMB, &it.DiskGB, &it.DiskUsedGB, &it.Version, &it.Zone, &it.PayType, &it.ExpireAt, &it.InstanceID, &it.Reconcile, &extra, &it.SyncedAt)
	it.Extras = decodeAnyMap(extra)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &it, nil
}

func (d *DB) ListCloudResourcesByCloudID(vendor, engine, cloudID string) ([]CloudInstance, error) {
	if engine == "" {
		engine = "postgres"
	}
	rows, err := d.Query(`SELECT id, tenant_id, vendor, COALESCE(engine,'postgres'), account_id, cloud_instance_id, name, region, status, cpu, memory_mb, disk_gb, disk_used_gb, version, zone, pay_type, expire_at, instance_id, reconcile, synced_at FROM tbl_cloud_instances WHERE vendor=? AND COALESCE(engine,'postgres')=? AND cloud_instance_id=?`, vendor, engine, cloudID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CloudInstance
	for rows.Next() {
		var it CloudInstance
		if err := rows.Scan(&it.ID, &it.TenantID, &it.Vendor, &it.Engine, &it.AccountID, &it.CloudID, &it.Name, &it.Region, &it.Status, &it.CPU, &it.MemoryMB, &it.DiskGB, &it.DiskUsedGB, &it.Version, &it.Zone, &it.PayType, &it.ExpireAt, &it.InstanceID, &it.Reconcile, &it.SyncedAt); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

func (d *DB) DeleteCloudResource(id string) error {
	_, err := d.Exec(`DELETE FROM tbl_cloud_instances WHERE id=?`, id)
	return err
}

// ListCloudResourcesByCloudIDLite 按云实例 ID 取清单，不读原始返回。
func (d *DB) ListCloudResourcesByCloudIDLite(tenantID, engine, cloudID string) ([]CloudInstance, error) {
	cloudID = strings.TrimSpace(cloudID)
	if cloudID == "" {
		return nil, nil
	}
	q := `SELECT id, tenant_id, vendor, COALESCE(engine,'postgres'), cloud_instance_id, region, instance_id FROM tbl_cloud_instances WHERE LOWER(cloud_instance_id)=LOWER(?)`
	args := []any{cloudID}
	if tid := strings.TrimSpace(tenantID); tid != "" {
		q += ` AND tenant_id=?`
		args = append(args, tid)
	}
	if eng := strings.TrimSpace(engine); eng != "" {
		q += ` AND COALESCE(engine,'postgres')=?`
		args = append(args, eng)
	}
	rows, err := d.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CloudInstance
	for rows.Next() {
		var it CloudInstance
		if err := rows.Scan(&it.ID, &it.TenantID, &it.Vendor, &it.Engine, &it.CloudID, &it.Region, &it.InstanceID); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// ListCloudResourcesForMatch 读取本租户某引擎的云清单，含原始返回，供内网地址对照。
func (d *DB) ListCloudResourcesForMatch(tenantID, engine string) ([]CloudInstance, error) {
	q := `SELECT id, tenant_id, vendor, COALESCE(engine,'postgres'), cloud_instance_id, region, instance_id, extras FROM tbl_cloud_instances WHERE 1=1`
	var args []any
	if tid := strings.TrimSpace(tenantID); tid != "" {
		q += ` AND tenant_id=?`
		args = append(args, tid)
	}
	if eng := strings.TrimSpace(engine); eng != "" {
		q += ` AND COALESCE(engine,'postgres')=?`
		args = append(args, eng)
	}
	rows, err := d.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CloudInstance
	for rows.Next() {
		var it CloudInstance
		var extra string
		if err := rows.Scan(&it.ID, &it.TenantID, &it.Vendor, &it.Engine, &it.CloudID, &it.Region, &it.InstanceID, &extra); err != nil {
			return nil, err
		}
		it.Extras = decodeAnyMap(extra)
		out = append(out, it)
	}
	return out, rows.Err()
}

// LinkCloudResourceIfUnbound 把尚未挂平台实例的云清单挂到这台实例。已挂其他实例的不改。
func (d *DB) LinkCloudResourceIfUnbound(id, instanceID string) error {
	id = strings.TrimSpace(id)
	instanceID = strings.TrimSpace(instanceID)
	if id == "" || instanceID == "" {
		return nil
	}
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := d.Exec(`UPDATE tbl_cloud_instances SET instance_id=?, reconcile=?, updated_at=? WHERE id=? AND COALESCE(instance_id,'')=''`,
		instanceID, "linked", now, id)
	return err
}

func (d *DB) UpdateCloudResourceOwnership(id, accountID, instanceID, reconcile string) error {
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := d.Exec(`UPDATE tbl_cloud_instances SET account_id=?, instance_id=?, reconcile=?, updated_at=? WHERE id=?`,
		accountID, instanceID, reconcile, now, id)
	return err
}

func (d *DB) GetCloudPostgresByCloudID(vendor, cloudID string) (*CloudInstance, error) {
	return d.GetCloudResourceByCloudID(vendor, "postgres", cloudID)
}

// ListPostgresCloudDisks 按平台实例 ID 或云实例 ID 取 PostgreSQL 购买磁盘，不按租户过滤。
func (d *DB) ListPostgresCloudDisks(instanceIDs, cloudIDs []string) ([]CloudInstance, error) {
	instanceIDs = compactStrings(instanceIDs)
	cloudIDs = compactStrings(cloudIDs)
	if len(instanceIDs) == 0 && len(cloudIDs) == 0 {
		return nil, nil
	}
	var args []any
	var conds []string
	if len(instanceIDs) > 0 {
		conds = append(conds, `instance_id IN (?`+strings.Repeat(",?", len(instanceIDs)-1)+`)`)
		for _, id := range instanceIDs {
			args = append(args, id)
		}
	}
	if len(cloudIDs) > 0 {
		conds = append(conds, `LOWER(cloud_instance_id) IN (?`+strings.Repeat(",?", len(cloudIDs)-1)+`)`)
		for _, id := range cloudIDs {
			args = append(args, strings.ToLower(id))
		}
	}
	q := `SELECT instance_id, cloud_instance_id, disk_gb, synced_at FROM tbl_cloud_instances WHERE COALESCE(engine,'postgres')='postgres' AND disk_gb>0 AND (` + strings.Join(conds, " OR ") + `)`
	rows, err := d.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CloudInstance
	for rows.Next() {
		var it CloudInstance
		if err := rows.Scan(&it.InstanceID, &it.CloudID, &it.DiskGB, &it.SyncedAt); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

func compactStrings(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

func (d *DB) GetCloudResourceByCloudID(vendor, engine, cloudID string) (*CloudInstance, error) {
	if engine == "" {
		engine = "postgres"
	}
	row := d.QueryRow(`SELECT id, tenant_id, vendor, COALESCE(engine,'postgres'), account_id, cloud_instance_id, name, region, status, cpu, memory_mb, disk_gb, disk_used_gb, version, zone, pay_type, expire_at, instance_id, reconcile, extras, synced_at FROM tbl_cloud_instances WHERE vendor=? AND COALESCE(engine,'postgres')=? AND cloud_instance_id=? ORDER BY updated_at DESC`, vendor, engine, cloudID)
	var it CloudInstance
	var extra string
	err := row.Scan(&it.ID, &it.TenantID, &it.Vendor, &it.Engine, &it.AccountID, &it.CloudID, &it.Name, &it.Region, &it.Status, &it.CPU, &it.MemoryMB, &it.DiskGB, &it.DiskUsedGB, &it.Version, &it.Zone, &it.PayType, &it.ExpireAt, &it.InstanceID, &it.Reconcile, &extra, &it.SyncedAt)
	it.Extras = decodeAnyMap(extra)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &it, nil
}

func (d *DB) CountCloudPostgresByCloudID(vendor, cloudID string) (int, error) {
	return d.CountCloudResourcesByCloudID(vendor, "postgres", cloudID)
}

func (d *DB) CountCloudResourcesByCloudID(vendor, engine, cloudID string) (int, error) {
	if engine == "" {
		engine = "postgres"
	}
	var n int
	err := d.QueryRow(`SELECT COUNT(1) FROM tbl_cloud_instances WHERE vendor=? AND COALESCE(engine,'postgres')=? AND cloud_instance_id=?`, vendor, engine, cloudID).Scan(&n)
	return n, err
}

func (d *DB) InstancesByCloudID(tenantID, vendor, cloudID string) ([]Instance, error) {
	q := `SELECT ` + instanceCols + ` FROM tbl_instances WHERE cloud_vendor=? AND cloud_instance_id=?`
	args := []any{vendor, cloudID}
	if tenantID != "" {
		q += ` AND COALESCE(tenant_id,'')=?`
		args = append(args, tenantID)
	}
	rows, err := d.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Instance
	for rows.Next() {
		it, err := scanInstance(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *it)
	}
	return out, rows.Err()
}

func (d *DB) SetInstanceCloudAccount(instanceID, accountID string) error {
	_, err := d.Exec(`UPDATE tbl_instances SET cloud_account_id=?, updated_at=? WHERE id=?`, accountID, time.Now().UTC().Format(time.RFC3339), instanceID)
	return err
}

func (d *DB) ListInstancesMissingCloudAccount(vendor string) ([]Instance, error) {
	rows, err := d.Query(`SELECT `+instanceCols+` FROM tbl_instances WHERE cloud_vendor=? AND COALESCE(cloud_account_id,'')='' AND COALESCE(cloud_instance_id,'')<>''`, vendor)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Instance
	for rows.Next() {
		it, err := scanInstance(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *it)
	}
	return out, rows.Err()
}

type CloudPolicy struct {
	ID          string `json:"id"`
	TenantID    string `json:"tenant_id"`
	AccountID   string `json:"account_id"`
	CloudID     string `json:"cloud_instance_id"`
	InstanceID  string `json:"instance_id"`
	Enabled     bool   `json:"enabled"`
	Severity    string `json:"severity"`
	RuleKeyword string `json:"rule_keyword"`
	Action      string `json:"action"`
	CapCPU      int    `json:"spec_cap_cpu"`
	CapMemoryMB int    `json:"spec_cap_memory"`
	DiskStepGB  int    `json:"disk_step_gb"`
	CooldownMin int    `json:"cooldown_min"`
	DailyMax    int    `json:"daily_max"`
	Window      string `json:"window"`
	Mode        string `json:"mode"`
	UpdatedAt   string `json:"updated_at"`
}

func (d *DB) SaveCloudPolicy(p *CloudPolicy) error {
	now := time.Now().UTC().Format(time.RFC3339)
	if p.Mode == "" {
		p.Mode = "ticket"
	}
	if p.DiskStepGB <= 0 {
		p.DiskStepGB = 10
	}
	en := 0
	if p.Enabled {
		en = 1
	}
	if p.ID == "" {
		p.ID = uuid.NewString()
		_, err := d.Exec(`INSERT INTO tbl_cloud_policies(id, tenant_id, account_id, cloud_instance_id, instance_id, enabled, severity, rule_keyword, action, spec_cap_cpu, spec_cap_memory, disk_step_gb, cooldown_min, daily_max, maint_window, mode, updated_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			p.ID, p.TenantID, p.AccountID, p.CloudID, p.InstanceID, en, p.Severity, p.RuleKeyword, p.Action, p.CapCPU, p.CapMemoryMB, p.DiskStepGB, p.CooldownMin, p.DailyMax, p.Window, p.Mode, now)
		p.UpdatedAt = now
		return err
	}
	_, err := d.Exec(`UPDATE tbl_cloud_policies SET account_id=?, cloud_instance_id=?, instance_id=?, enabled=?, severity=?, rule_keyword=?, action=?, spec_cap_cpu=?, spec_cap_memory=?, disk_step_gb=?, cooldown_min=?, daily_max=?, maint_window=?, mode=?, updated_at=? WHERE id=?`,
		p.AccountID, p.CloudID, p.InstanceID, en, p.Severity, p.RuleKeyword, p.Action, p.CapCPU, p.CapMemoryMB, p.DiskStepGB, p.CooldownMin, p.DailyMax, p.Window, p.Mode, now, p.ID)
	p.UpdatedAt = now
	return err
}

func (d *DB) ListCloudPolicies(tenantID string) ([]CloudPolicy, error) {
	q := `SELECT id, tenant_id, account_id, cloud_instance_id, instance_id, enabled, severity, rule_keyword, action, spec_cap_cpu, spec_cap_memory, disk_step_gb, cooldown_min, daily_max, maint_window, mode, updated_at FROM tbl_cloud_policies WHERE 1=1`
	var args []any
	if tenantID != "" {
		q += ` AND tenant_id=?`
		args = append(args, tenantID)
	}
	rows, err := d.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CloudPolicy
	for rows.Next() {
		var p CloudPolicy
		var en int
		if err := rows.Scan(&p.ID, &p.TenantID, &p.AccountID, &p.CloudID, &p.InstanceID, &en, &p.Severity, &p.RuleKeyword, &p.Action, &p.CapCPU, &p.CapMemoryMB, &p.DiskStepGB, &p.CooldownMin, &p.DailyMax, &p.Window, &p.Mode, &p.UpdatedAt); err != nil {
			return nil, err
		}
		p.Enabled = en != 0
		out = append(out, p)
	}
	return out, rows.Err()
}

func (d *DB) ListEnabledCloudPolicies() ([]CloudPolicy, error) {
	list, err := d.ListCloudPolicies("")
	if err != nil {
		return nil, err
	}
	var out []CloudPolicy
	for _, p := range list {
		if p.Enabled {
			out = append(out, p)
		}
	}
	return out, nil
}

type CloudCursor struct {
	ID            string `json:"id"`
	TenantID      string `json:"tenant_id"`
	Vendor        string `json:"vendor"`
	Engine        string `json:"engine"`
	AccountID     string `json:"account_id"`
	CloudID       string `json:"cloud_instance_id"`
	DataType      string `json:"data_type"`
	CursorAt      string `json:"cursor_at"`
	Status        string `json:"status"`
	Error         string `json:"error"`
	LastCount     int    `json:"last_count"`
	FailCount     int    `json:"fail_count"`
	UpdatedAt     string `json:"updated_at"`
	GapFrom       string `json:"gap_from,omitempty"`
	GapTo         string `json:"gap_to,omitempty"`
	ProducedAt    string `json:"produced_at,omitempty"`
	IngestedAt    string `json:"ingested_at,omitempty"`
	IngestedCount int    `json:"ingested_count"`
}

func (d *DB) GetCloudCursor(vendor, engine, accountID, cloudID, dataType string) (*CloudCursor, error) {
	row := d.QueryRow(`SELECT id, tenant_id, vendor, engine, account_id, cloud_instance_id, data_type, cursor_at, status, error, last_count, fail_count, updated_at, gap_from, gap_to, produced_at, ingested_at, ingested_count
		FROM tbl_cloud_sync_cursors WHERE vendor=? AND engine=? AND account_id=? AND cloud_instance_id=? AND data_type=?`,
		vendor, engine, accountID, cloudID, dataType)
	var c CloudCursor
	err := row.Scan(&c.ID, &c.TenantID, &c.Vendor, &c.Engine, &c.AccountID, &c.CloudID, &c.DataType, &c.CursorAt, &c.Status, &c.Error, &c.LastCount, &c.FailCount, &c.UpdatedAt, &c.GapFrom, &c.GapTo, &c.ProducedAt, &c.IngestedAt, &c.IngestedCount)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

func (d *DB) SaveCloudCursor(c *CloudCursor) error {
	now := time.Now().UTC().Format(time.RFC3339)
	exist, err := d.GetCloudCursor(c.Vendor, c.Engine, c.AccountID, c.CloudID, c.DataType)
	if err != nil {
		return err
	}
	if exist == nil {
		c.ID = uuid.NewString()
		_, err = d.Exec(`INSERT INTO tbl_cloud_sync_cursors(id, tenant_id, vendor, engine, account_id, cloud_instance_id, data_type, cursor_at, status, error, last_count, fail_count, updated_at, gap_from, gap_to, produced_at, ingested_at, ingested_count)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			c.ID, c.TenantID, c.Vendor, c.Engine, c.AccountID, c.CloudID, c.DataType, c.CursorAt, c.Status, c.Error, c.LastCount, c.FailCount, now, c.GapFrom, c.GapTo, c.ProducedAt, c.IngestedAt, c.IngestedCount)
		return err
	}
	c.ID = exist.ID
	_, err = d.Exec(`UPDATE tbl_cloud_sync_cursors SET cursor_at=?, status=?, error=?, last_count=?, fail_count=?, updated_at=?,
		gap_from=CASE WHEN ? <> '' THEN ? ELSE gap_from END,
		gap_to=CASE WHEN ? <> '' THEN ? ELSE gap_to END,
		produced_at=CASE WHEN ? <> '' THEN ? ELSE produced_at END,
		ingested_at=CASE WHEN ? <> '' THEN ? ELSE ingested_at END
		WHERE id=?`,
		c.CursorAt, c.Status, c.Error, c.LastCount, c.FailCount, now,
		c.GapFrom, c.GapFrom, c.GapTo, c.GapTo, c.ProducedAt, c.ProducedAt, c.IngestedAt, c.IngestedAt, exist.ID)
	return err
}

func (d *DB) ResetSlowIngested(vendor, engine, accountID, cloudID string) error {
	_, err := d.Exec(`UPDATE tbl_cloud_sync_cursors SET ingested_count=0, ingested_at='' WHERE vendor=? AND engine=? AND account_id=? AND cloud_instance_id=? AND data_type='slow_log'`,
		vendor, engine, accountID, cloudID)
	return err
}

func (d *DB) SetSlowIngested(vendor, engine, accountID, cloudID string, n int, at string) error {
	_, err := d.Exec(`UPDATE tbl_cloud_sync_cursors SET ingested_count=?, ingested_at=? WHERE vendor=? AND engine=? AND account_id=? AND cloud_instance_id=? AND data_type='slow_log'`,
		n, at, vendor, engine, accountID, cloudID)
	return err
}

func (d *DB) AddSlowIngested(vendor, engine, accountID, cloudID string, n int, at string) error {
	_, err := d.Exec(`UPDATE tbl_cloud_sync_cursors SET ingested_count=ingested_count+?, ingested_at=? WHERE vendor=? AND engine=? AND account_id=? AND cloud_instance_id=? AND data_type='slow_log'`,
		n, at, vendor, engine, accountID, cloudID)
	return err
}

func (d *DB) CountQueuedCursors() (int, error) {
	var n int
	err := d.QueryRow(`SELECT COUNT(1) FROM tbl_cloud_sync_cursors WHERE status='queued'`).Scan(&n)
	return n, err
}

type CloudSlowLog struct {
	ID          string `json:"id"`
	TenantID    string `json:"tenant_id"`
	Vendor      string `json:"vendor"`
	Engine      string `json:"engine"`
	AccountID   string `json:"account_id"`
	CloudID     string `json:"cloud_instance_id"`
	LogTime     string `json:"log_time"`
	DBName      string `json:"db_name"`
	DBUser      string `json:"db_user"`
	Client      string `json:"client"`
	Duration    int    `json:"duration_ms"`
	SQL         string `json:"sql_text"`
	Fingerprint string `json:"fingerprint"`
	Raw         string `json:"-"`
	Dedupe      string `json:"-"`
}

type CloudSlowStat struct {
	Fingerprint string `json:"fingerprint"`
	SQL         string `json:"sql_text"`
	LastTime    string `json:"last_time"`
	Calls       int    `json:"calls"`
	TotalMS     int    `json:"total_ms"`
	AvgMS       int    `json:"avg_ms"`
	DBName      string `json:"db_name"`
	DBUser      string `json:"db_user"`
	Client      string `json:"client"`
}

type CloudSlowPoint struct {
	Bucket string `json:"bucket"`
	Count  int    `json:"count"`
}

type CloudSlowSpread struct {
	Label string `json:"label"`
	Count int    `json:"count"`
}

func (d *DB) InsertCloudSlowLogs(rows []CloudSlowLog) error {
	const chunk = 100
	for i := 0; i < len(rows); i += chunk {
		end := i + chunk
		if end > len(rows) {
			end = len(rows)
		}
		if err := d.insertCloudSlowChunk(rows[i:end]); err != nil {
			return err
		}
	}
	return nil
}

func (d *DB) insertCloudSlowChunk(rows []CloudSlowLog) error {
	if len(rows) == 0 {
		return nil
	}
	var b strings.Builder
	b.WriteString(`INSERT INTO tbl_cloud_slow_logs(id, tenant_id, vendor, engine, account_id, cloud_instance_id, log_time, db_name, db_user, client, duration_ms, sql_text, fingerprint, raw_json, dedupe_key, created_at) VALUES `)
	args := make([]any, 0, len(rows)*16)
	now := time.Now().UTC().Format(time.RFC3339)
	for i, row := range rows {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString("(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)")
		id := row.ID
		if id == "" {
			id = uuid.NewString()
		}
		args = append(args, id, row.TenantID, row.Vendor, row.Engine, row.AccountID, row.CloudID, row.LogTime, row.DBName, row.DBUser, row.Client, row.Duration, row.SQL, row.Fingerprint, row.Raw, row.Dedupe, now)
	}
	b.WriteString(` ON CONFLICT (vendor, engine, cloud_instance_id, dedupe_key) WHERE dedupe_key <> '' DO NOTHING`)
	_, err := d.Exec(b.String(), args...)
	return err
}

func (d *DB) InsertCloudSlowLog(row *CloudSlowLog) error {
	if row.ID == "" {
		row.ID = uuid.NewString()
	}
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := d.Exec(`INSERT INTO tbl_cloud_slow_logs(id, tenant_id, vendor, engine, account_id, cloud_instance_id, log_time, db_name, db_user, client, duration_ms, sql_text, fingerprint, raw_json, dedupe_key, created_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT DO NOTHING`,
		row.ID, row.TenantID, row.Vendor, row.Engine, row.AccountID, row.CloudID, row.LogTime, row.DBName, row.DBUser, row.Client, row.Duration, row.SQL, row.Fingerprint, row.Raw, row.Dedupe, now)
	return err
}

func (d *DB) ListCloudSlowLogs(cloudID, from, to, dbName, keyword string, minMS, limit int) ([]CloudSlowLog, error) {
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	q := `SELECT id, tenant_id, vendor, engine, account_id, cloud_instance_id, log_time, db_name, db_user, client, duration_ms, sql_text, fingerprint
		FROM tbl_cloud_slow_logs WHERE cloud_instance_id=?`
	args := []any{cloudID}
	q, args = appendSlowRange(q, args, from, to)
	if dbName != "" {
		q += ` AND db_name=?`
		args = append(args, dbName)
	}
	if minMS > 0 {
		q += ` AND duration_ms>=?`
		args = append(args, minMS)
	}
	if keyword != "" {
		q += ` AND sql_text LIKE ?`
		args = append(args, "%"+keyword+"%")
	}
	q += ` ORDER BY log_time DESC LIMIT ?`
	args = append(args, limit)
	rows, err := d.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CloudSlowLog
	for rows.Next() {
		var r CloudSlowLog
		if err := rows.Scan(&r.ID, &r.TenantID, &r.Vendor, &r.Engine, &r.AccountID, &r.CloudID, &r.LogTime, &r.DBName, &r.DBUser, &r.Client, &r.Duration, &r.SQL, &r.Fingerprint); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func appendSlowRange(q string, args []any, from, to string) (string, []any) {
	if strings.TrimSpace(from) != "" {
		q += ` AND log_time::timestamptz >= ?::timestamptz`
		args = append(args, strings.TrimSpace(from))
	}
	if strings.TrimSpace(to) != "" {
		q += ` AND log_time::timestamptz <= ?::timestamptz`
		args = append(args, strings.TrimSpace(to))
	}
	return q, args
}

func (d *DB) CountCloudSlowLogsSince(cloudID string, since time.Time) (int, error) {
	var n int
	err := d.QueryRow(`SELECT COUNT(*) FROM tbl_cloud_slow_logs WHERE cloud_instance_id=? AND log_time >= ?`, cloudID, since.UTC().Format(time.RFC3339)).Scan(&n)
	return n, err
}

func (d *DB) CountCloudSlowLogsSinceIDs(cloudIDs []string, since time.Time) (map[string]int, error) {
	out := map[string]int{}
	ids := make([]string, 0, len(cloudIDs))
	seen := map[string]struct{}{}
	for _, id := range cloudIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return out, nil
	}
	q := `SELECT cloud_instance_id, COUNT(*) FROM tbl_cloud_slow_logs WHERE cloud_instance_id IN (?` + strings.Repeat(",?", len(ids)-1) + `) AND log_time >= ? GROUP BY cloud_instance_id`
	args := make([]any, 0, len(ids)+1)
	for _, id := range ids {
		args = append(args, id)
	}
	args = append(args, since.UTC().Format(time.RFC3339))
	rows, err := d.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

func (d *DB) CloudSlowTrend(cloudID, from, to, unit string) ([]CloudSlowPoint, error) {
	trunc := "minute"
	if unit == "hour" {
		trunc = "hour"
	}
	q := fmt.Sprintf(`SELECT to_char(date_trunc('%s', log_time::timestamptz AT TIME ZONE 'Asia/Shanghai'), 'YYYY-MM-DD HH24:MI'), COUNT(*)
		FROM tbl_cloud_slow_logs WHERE cloud_instance_id=?`, trunc)
	args := []any{cloudID}
	q, args = appendSlowRange(q, args, from, to)
	q += ` GROUP BY 1 ORDER BY 1`
	rows, err := d.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CloudSlowPoint{}
	for rows.Next() {
		var p CloudSlowPoint
		if err := rows.Scan(&p.Bucket, &p.Count); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (d *DB) CloudSlowSpread(cloudID, from, to string) ([]CloudSlowSpread, error) {
	q := `SELECT
		COUNT(*) FILTER (WHERE duration_ms >= 1000 AND duration_ms < 2000),
		COUNT(*) FILTER (WHERE duration_ms >= 2000 AND duration_ms < 3000),
		COUNT(*) FILTER (WHERE duration_ms >= 3000 AND duration_ms < 4000),
		COUNT(*) FILTER (WHERE duration_ms >= 4000 AND duration_ms < 5000),
		COUNT(*) FILTER (WHERE duration_ms >= 5000 AND duration_ms < 10000),
		COUNT(*) FILTER (WHERE duration_ms >= 10000)
		FROM tbl_cloud_slow_logs WHERE cloud_instance_id=?`
	args := []any{cloudID}
	q, args = appendSlowRange(q, args, from, to)
	var a, b, c, e, f, g int
	if err := d.QueryRow(q, args...).Scan(&a, &b, &c, &e, &f, &g); err != nil {
		return nil, err
	}
	return []CloudSlowSpread{
		{Label: "1–2 秒", Count: a},
		{Label: "2–3 秒", Count: b},
		{Label: "3–4 秒", Count: c},
		{Label: "4–5 秒", Count: e},
		{Label: "5–10 秒", Count: f},
		{Label: "10 秒以上", Count: g},
	}, nil
}

func (d *DB) CloudSlowStats(cloudID, from, to string) ([]CloudSlowStat, error) {
	q := `SELECT fingerprint, MAX(sql_text), MAX(log_time), COUNT(*), COALESCE(SUM(duration_ms),0), COALESCE(AVG(duration_ms),0)::int,
		MAX(db_name), MAX(db_user), MAX(client)
		FROM tbl_cloud_slow_logs WHERE cloud_instance_id=?`
	args := []any{cloudID}
	q, args = appendSlowRange(q, args, from, to)
	q += ` GROUP BY fingerprint ORDER BY SUM(duration_ms) DESC LIMIT 100`
	rows, err := d.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CloudSlowStat{}
	for rows.Next() {
		var s CloudSlowStat
		if err := rows.Scan(&s.Fingerprint, &s.SQL, &s.LastTime, &s.Calls, &s.TotalMS, &s.AvgMS, &s.DBName, &s.DBUser, &s.Client); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func (d *DB) PurgeCloudSlowLogs(before string) error {
	_, err := d.Exec(`DELETE FROM tbl_cloud_slow_logs WHERE log_time<>'' AND log_time<?`, before)
	return err
}

func (d *DB) PurgeCloudSlowLogsBatch(before string, limit int) (int, error) {
	if limit <= 0 {
		limit = 5000
	}
	res, err := d.Exec(`DELETE FROM tbl_cloud_slow_logs WHERE id IN (
		SELECT id FROM tbl_cloud_slow_logs WHERE log_time <> '' AND log_time < ? ORDER BY log_time LIMIT ?)`, before, limit)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

func (d *DB) AddCloudEvent(tenantID, vendor, accountID, cloudID, eventType, message, at string) error {
	if at == "" {
		at = time.Now().UTC().Format(time.RFC3339)
	}
	_, err := d.Exec(`INSERT INTO tbl_cloud_events(id, tenant_id, vendor, account_id, cloud_instance_id, event_type, message, event_at, created_at)
		VALUES(?,?,?,?,?,?,?,?,?) ON CONFLICT DO NOTHING`,
		uuid.NewString(), tenantID, vendor, accountID, cloudID, eventType, message, at, time.Now().UTC().Format(time.RFC3339))
	return err
}

func (d *DB) RecentCloudSwitch(vendor, cloudID string, since string) (bool, error) {
	var n int
	err := d.QueryRow(`SELECT COUNT(1) FROM tbl_cloud_events WHERE vendor=? AND cloud_instance_id=? AND event_type='switchover' AND event_at>=?`,
		vendor, cloudID, since).Scan(&n)
	return n > 0, err
}

func (d *DB) UpdateIssueSQL(id, sql string) error {
	it, err := d.GetIssue(id)
	if err != nil {
		return err
	}
	if it != nil && IssueHasSQLVersion(it.IssueType) {
		return errors.New("DDL、DML、DQL 不能直接改正文")
	}
	_, err = d.Exec(`UPDATE tbl_issues SET sql_content=?, updated_at=? WHERE id=?`, sql, time.Now().UTC().Format(time.RFC3339), id)
	return err
}

func (d *DB) CountOpenCloudChanges(cloudID, exceptIssueID string) (int, error) {
	rows, err := d.Query(`SELECT id, sql_content FROM tbl_issues WHERE issue_type IN (?,?,?,?,?) AND status IN ('pending','approved','running')`,
		IssueTypeCloudPg, IssueTypeCloudMysql, IssueTypeCloudRedis, IssueTypeCloudKafka, IssueTypeCloudHost)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var id, raw string
		if rows.Scan(&id, &raw) != nil || id == exceptIssueID {
			continue
		}
		if strings.Contains(raw, `"cloud_instance_id":"`+cloudID+`"`) {
			n++
		}
	}
	return n, rows.Err()
}

func (d *DB) CountCloudActionsSince(cloudID, action, since string) (int, error) {
	rows, err := d.Query(`SELECT sql_content, created_at FROM tbl_issues WHERE issue_type IN (?,?,?,?,?) AND created_at>=?`,
		IssueTypeCloudPg, IssueTypeCloudMysql, IssueTypeCloudRedis, IssueTypeCloudKafka, IssueTypeCloudHost, since)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var raw, at string
		if rows.Scan(&raw, &at) != nil {
			continue
		}
		if strings.Contains(raw, `"cloud_instance_id":"`+cloudID+`"`) && strings.Contains(raw, `"action":"`+action+`"`) {
			n++
		}
	}
	return n, rows.Err()
}

func (d *DB) LastCloudActionAt(cloudID, action string) (string, error) {
	rows, err := d.Query(`SELECT sql_content, created_at FROM tbl_issues WHERE issue_type IN (?,?,?,?,?) ORDER BY created_at DESC LIMIT 100`,
		IssueTypeCloudPg, IssueTypeCloudMysql, IssueTypeCloudRedis, IssueTypeCloudKafka, IssueTypeCloudHost)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	for rows.Next() {
		var raw, at string
		if rows.Scan(&raw, &at) != nil {
			continue
		}
		if strings.Contains(raw, `"cloud_instance_id":"`+cloudID+`"`) && strings.Contains(raw, `"action":"`+action+`"`) {
			return at, nil
		}
	}
	return "", rows.Err()
}

func (d *DB) ListRunningCloudIssues() ([]*Issue, error) {
	rows, err := d.Query(`SELECT id FROM tbl_issues WHERE issue_type IN (?,?,?,?,?) AND status=?`,
		IssueTypeCloudPg, IssueTypeCloudMysql, IssueTypeCloudRedis, IssueTypeCloudKafka, IssueTypeCloudHost, StatusRunning)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Issue
	for rows.Next() {
		var id string
		if rows.Scan(&id) != nil {
			continue
		}
		it, err := d.GetIssue(id)
		if err != nil || it == nil {
			continue
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

func (d *DB) ListFiringAlertsForHeal() ([]Alert, error) {
	rows, err := d.Query(`SELECT id, severity, title, rule_id, labels, handle, status FROM tbl_alerts WHERE status=? AND handle<>?`, AlertStatusFiring, AlertHandleSilenced)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Alert
	for rows.Next() {
		var a Alert
		var labels string
		if err := rows.Scan(&a.ID, &a.Severity, &a.Title, &a.RuleID, &labels, &a.Handle, &a.Status); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(labels), &a.Labels)
		out = append(out, a)
	}
	return out, rows.Err()
}
