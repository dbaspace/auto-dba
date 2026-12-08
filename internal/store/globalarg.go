package store

import (
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"time"
)

func (d *DB) invalidateArgCache(key string) {
	if d == nil {
		return
	}
	d.argCacheMu.Lock()
	defer d.argCacheMu.Unlock()
	if d.argCache == nil {
		return
	}
	if key == "" {
		d.argCache = nil
		return
	}
	delete(d.argCache, key)
}

const ArgLoginIdleTimeoutMin = "login_idle_timeout_min"
const ArgUserWatermarkEnabled = "user_watermark_enabled"
const ArgIssueGlobalApproverWhitelist = "issue_global_approver_whitelist"
const ArgTicketDDLLongStmtTimeoutMinutes = "ticket_ddl_long_stmt_timeout_minutes"
const ArgTicketDDLConstraintCheckEnabled = "ticket_ddl_constraint_check_enabled"
const ArgTicketDMLLockTimeoutSeconds = "ticket_dml_lock_timeout_seconds"
const ArgQueryDefaultLimit = "query_default_limit"
const ArgQueryMaxLimit = "query_max_limit"
const ArgPATQueryMaxLimit = "pat_query_max_limit"
const ArgSlotMonitorCollectIntervalSec = "slot_monitor_collect_interval_sec"

const (
	defaultQueryDefaultLimit = 1000
	defaultQueryMaxLimit     = 10000
	defaultPATQueryMaxLimit  = 500
	queryLimitSanityMax      = 100000
)

const defaultTicketDDLLongStmtTimeout = 6 * time.Hour
const defaultTicketDMLLockTimeout = 30 * time.Second

func (d *DB) ListGlobalArgs() ([]GlobalArg, error) {
	rows, err := d.Query(`SELECT key, value, description, updated_at FROM tbl_global_args ORDER BY key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []GlobalArg
	for rows.Next() {
		var a GlobalArg
		if err := rows.Scan(&a.Key, &a.Value, &a.Description, &a.UpdatedAt); err != nil {
			return nil, err
		}
		if a.Key == KeyLdapConfig || a.Key == KeyGoInception {
			continue
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (d *DB) GetGlobalArg(key string) (string, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return "", nil
	}
	if d != nil {
		d.argCacheMu.Lock()
		if d.argCache != nil {
			if e, ok := d.argCache[key]; ok && time.Since(e.at) < argCacheTTL {
				v := e.value
				d.argCacheMu.Unlock()
				return v, nil
			}
		}
		d.argCacheMu.Unlock()
	}
	var v string
	err := d.QueryRow(`SELECT value FROM tbl_global_args WHERE key=?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		v = ""
		err = nil
	}
	if err != nil {
		return "", err
	}
	if d != nil {
		d.argCacheMu.Lock()
		if d.argCache == nil {
			d.argCache = map[string]argCacheEntry{}
		}
		d.argCache[key] = argCacheEntry{value: v, at: time.Now()}
		d.argCacheMu.Unlock()
	}
	return v, nil
}

func (d *DB) CreateGlobalArg(key, value, desc string) error {
	key = strings.TrimSpace(key)
	if key == "" {
		return errors.New("key 必填")
	}
	var exists int
	_ = d.QueryRow(`SELECT COUNT(1) FROM tbl_global_args WHERE key=?`, key).Scan(&exists)
	if exists > 0 {
		return errors.New("参数键已存在")
	}
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := d.Exec(`INSERT INTO tbl_global_args(key, value, description, updated_at) VALUES(?,?,?,?)`, key, value, desc, now)
	if err == nil {
		d.invalidateArgCache(key)
	}
	return err
}

func (d *DB) SetGlobalArg(key, value, desc string) error {
	now := time.Now().UTC().Format(time.RFC3339)
	var exists int
	_ = d.QueryRow(`SELECT COUNT(1) FROM tbl_global_args WHERE key=?`, key).Scan(&exists)
	var err error
	if exists > 0 {
		_, err = d.Exec(`UPDATE tbl_global_args SET value=?, description=?, updated_at=? WHERE key=?`, value, desc, now, key)
	} else {
		_, err = d.Exec(`INSERT INTO tbl_global_args(key, value, description, updated_at) VALUES(?,?,?,?)`, key, value, desc, now)
	}
	if err == nil {
		d.invalidateArgCache(key)
	}
	return err
}

// EnsureGlobalArgDefault 仅在参数不存在时写入默认值，不覆盖已有配置。
func (d *DB) EnsureGlobalArgDefault(key, value, desc string) error {
	key = strings.TrimSpace(key)
	if key == "" {
		return nil
	}
	var exists int
	_ = d.QueryRow(`SELECT COUNT(1) FROM tbl_global_args WHERE key=?`, key).Scan(&exists)
	if exists > 0 {
		return nil
	}
	return d.SetGlobalArg(key, value, desc)
}

func (d *DB) DeleteGlobalArg(key string) error {
	res, err := d.Exec(`DELETE FROM tbl_global_args WHERE key=?`, key)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return errors.New("参数不存在")
	}
	d.invalidateArgCache(key)
	return nil
}

// ParseDDLConstraintCheckEnabled 缺省、空、未识别值都视为开启。
// 仅显式 false / 0 / no / off（忽略大小写与空白）才关闭。
func ParseDDLConstraintCheckEnabled(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "false", "0", "no", "off":
		return false
	default:
		return true
	}
}

// TicketDDLConstraintCheckEnabled 读取 DDL 约束检查总开关。未配置或读失败时开启。
func (d *DB) TicketDDLConstraintCheckEnabled() bool {
	if d == nil {
		return true
	}
	v, err := d.GetGlobalArg(ArgTicketDDLConstraintCheckEnabled)
	if err != nil {
		return true
	}
	return ParseDDLConstraintCheckEnabled(v)
}

func (d *DB) BoolArg(key string, def bool) bool {
	v, err := d.GetGlobalArg(key)
	if err != nil || strings.TrimSpace(v) == "" {
		return def
	}
	v = strings.ToLower(strings.TrimSpace(v))
	return v == "1" || v == "true" || v == "yes" || v == "on"
}

// LoginIdleTimeoutMin 返回登录闲置超时分钟数。空/非法回退 def（通常 30）；显式 0 表示关闭。
func (d *DB) LoginIdleTimeoutMin(def int) int {
	if def < 0 {
		def = 30
	}
	if d == nil {
		return def
	}
	v, err := d.GetGlobalArg(ArgLoginIdleTimeoutMin)
	if err != nil || strings.TrimSpace(v) == "" {
		return def
	}
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || n < 0 {
		return def
	}
	return n
}

// QueryMaxLimit 最大查询条数硬顶；非法/空回退 10000，静默夹到 [1,100000]。
func (d *DB) QueryMaxLimit() int {
	n := d.intArg(ArgQueryMaxLimit, defaultQueryMaxLimit)
	if n < 1 {
		n = defaultQueryMaxLimit
	}
	if n > queryLimitSanityMax {
		n = queryLimitSanityMax
	}
	return n
}

// QueryDefaultLimit 默认查询条数；非法/空回退 1000，且不超过 QueryMaxLimit。
func (d *DB) QueryDefaultLimit() int {
	max := d.QueryMaxLimit()
	n := d.intArg(ArgQueryDefaultLimit, defaultQueryDefaultLimit)
	if n < 1 {
		n = defaultQueryDefaultLimit
	}
	if n > max {
		n = max
	}
	return n
}

// PATQueryMaxLimit 是 PAT 单次查询行数硬顶，默认 500。不改变浏览器的 QueryMaxLimit。
func (d *DB) PATQueryMaxLimit() int {
	n := d.intArg(ArgPATQueryMaxLimit, defaultPATQueryMaxLimit)
	if n < 1 {
		n = defaultPATQueryMaxLimit
	}
	if n > queryLimitSanityMax {
		n = queryLimitSanityMax
	}
	return n
}

func (d *DB) intArg(key string, def int) int {
	if d == nil {
		return def
	}
	v, err := d.GetGlobalArg(key)
	if err != nil || strings.TrimSpace(v) == "" {
		return def
	}
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil {
		return def
	}
	return n
}

// TicketDDLLongStmtTimeout DDL 工单长耗时语句单条超时；未配置、非法或 <=0 时为 6 小时。
func (d *DB) TicketDDLLongStmtTimeout() time.Duration {
	if d == nil {
		return defaultTicketDDLLongStmtTimeout
	}
	v, err := d.GetGlobalArg(ArgTicketDDLLongStmtTimeoutMinutes)
	if err != nil {
		return defaultTicketDDLLongStmtTimeout
	}
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || n <= 0 {
		return defaultTicketDDLLongStmtTimeout
	}
	return time.Duration(n) * time.Minute
}

// TicketDMLLockTimeout DML 获取 PostgreSQL 锁的最长等待时间；未配置时为 30 秒，0 表示关闭。
func (d *DB) TicketDMLLockTimeout() time.Duration {
	if d == nil {
		return defaultTicketDMLLockTimeout
	}
	v, err := d.GetGlobalArg(ArgTicketDMLLockTimeoutSeconds)
	if err != nil {
		return defaultTicketDMLLockTimeout
	}
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil {
		return defaultTicketDMLLockTimeout
	}
	if n <= 0 {
		return 0
	}
	return time.Duration(n) * time.Second
}

// copyUserWatermarkFromArg 列刚加上时，把仍开着的全局参数抄到已有通知行。之后不再回读该参数。
func (d *DB) copyUserWatermarkFromArg() error {
	if d == nil || !d.BoolArg(ArgUserWatermarkEnabled, false) {
		return nil
	}
	_, err := d.Exec(`UPDATE tbl_system_notices SET user_watermark_enabled=1`)
	return err
}

// UserWatermarkEnabled 是否开启用户水印。读系统通知上的开关，没有设置行时关闭。
func (d *DB) UserWatermarkEnabled() bool {
	if d == nil {
		return false
	}
	it, err := d.GetSystemNoticeSettings()
	if err != nil || it == nil {
		return false
	}
	return it.UserWatermarkEnabled
}
