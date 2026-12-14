package store

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	_ "github.com/jackc/pgx/v4/stdlib"
)

type DB struct {
	mu     sync.RWMutex
	db     *sql.DB
	driver string

	// 进程内短缓存：降低远程库 RTT 下登录/Me 的重复全表菜单与全局参数查询
	menuCacheMu sync.RWMutex
	menuCache   []Menu
	menuCacheAt time.Time

	argCacheMu sync.Mutex
	argCache   map[string]argCacheEntry

	// roleGrantMu 保护 freezeRoleGrants。已有角色绑定时，本次种子不再插入 tbl_role_menus。
	roleGrantMu      sync.Mutex
	freezeRoleGrants bool
}

type argCacheEntry struct {
	value string
	at    time.Time
}

const (
	menuCacheTTL = 30 * time.Second
	argCacheTTL  = 15 * time.Second
)

// PoolSettings 元库连接池参数；零值字段在 Open 时使用默认。
type PoolSettings struct {
	MaxOpenConns    int
	MaxIdleConns    int
	ConnMaxLifetime time.Duration
	ConnMaxIdleTime time.Duration
}

const (
	defaultMaxOpenConns    = 50
	defaultMaxIdleConns    = 10
	defaultConnMaxLifetime = 30 * time.Minute
	defaultConnMaxIdleTime = 5 * time.Minute
	defaultPingTimeout     = 10 * time.Second
)

func DefaultPoolSettings() PoolSettings {
	return PoolSettings{
		MaxOpenConns:    defaultMaxOpenConns,
		MaxIdleConns:    defaultMaxIdleConns,
		ConnMaxLifetime: defaultConnMaxLifetime,
		ConnMaxIdleTime: defaultConnMaxIdleTime,
	}
}

func applyPool(db *sql.DB, p PoolSettings) {
	def := DefaultPoolSettings()
	maxOpen := p.MaxOpenConns
	if maxOpen <= 0 {
		maxOpen = def.MaxOpenConns
	}
	maxIdle := p.MaxIdleConns
	if maxIdle <= 0 {
		maxIdle = def.MaxIdleConns
	}
	if maxIdle > maxOpen {
		maxIdle = maxOpen
	}
	lifetime := p.ConnMaxLifetime
	if lifetime <= 0 {
		lifetime = def.ConnMaxLifetime
	}
	idleTime := p.ConnMaxIdleTime
	if idleTime <= 0 {
		idleTime = def.ConnMaxIdleTime
	}
	db.SetMaxOpenConns(maxOpen)
	db.SetMaxIdleConns(maxIdle)
	db.SetConnMaxLifetime(lifetime)
	db.SetConnMaxIdleTime(idleTime)
}

func (d *DB) Ping() error {
	if d == nil {
		return fmt.Errorf("db not open")
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.db == nil {
		return fmt.Errorf("db not open")
	}
	return d.db.Ping()
}

// ApplyPool 热更新连接池参数（DSN 不变）。
func (d *DB) ApplyPool(p PoolSettings) {
	if d == nil {
		return
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.db != nil {
		applyPool(d.db, p)
	}
}

// Reopen 用新 DSN 打开连接并替换底层 *sql.DB（含 migrate/seed）。
func (d *DB) Reopen(driver, dsn string, pool PoolSettings) error {
	nd, err := Open(driver, dsn, pool)
	if err != nil {
		return err
	}
	d.mu.Lock()
	old := d.db
	d.db = nd.db
	d.driver = nd.driver
	nd.db = nil
	d.mu.Unlock()
	if old != nil {
		_ = old.Close()
	}
	return nil
}

// Open 打开元库。可选传入 PoolSettings；省略时使用默认池上限。
func Open(driver, dsn string, pool ...PoolSettings) (*DB, error) {
	d, err := OpenWithoutMigrate(driver, dsn, pool...)
	if err != nil {
		return nil, err
	}
	if err := d.migrateFast(); err != nil {
		d.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	if err := d.seedFast(); err != nil {
		d.Close()
		return nil, fmt.Errorf("seed: %w", err)
	}
	return d, nil
}

// OpenWithoutMigrate 仅连通元库（假设 schema 已存在），供集成测试在无 migrate 权限的库上使用。
func OpenWithoutMigrate(driver, dsn string, pool ...PoolSettings) (*DB, error) {
	if driver == "" {
		driver = "postgres"
	}
	if driver != "postgres" {
		return nil, fmt.Errorf("unsupported db driver %q, only postgres is supported", driver)
	}
	if err := ensurePostgresDatabase(dsn); err != nil {
		return nil, err
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, err
	}
	var p PoolSettings
	if len(pool) > 0 {
		p = pool[0]
	}
	applyPool(db, p)

	pingCtx, cancel := context.WithTimeout(context.Background(), defaultPingTimeout)
	defer cancel()
	if err := db.PingContext(pingCtx); err != nil {
		db.Close()
		return nil, err
	}
	return &DB{db: db, driver: driver}, nil
}

func ensurePostgresDatabase(dsn string) error {
	u, err := url.Parse(dsn)
	if err != nil {
		return fmt.Errorf("parse dsn: %w", err)
	}
	dbName := strings.TrimPrefix(u.Path, "/")
	if dbName == "" || dbName == "postgres" {
		return nil
	}
	admin := *u
	admin.Path = "/postgres"
	adb, err := sql.Open("pgx", admin.String())
	if err != nil {
		return fmt.Errorf("open postgres: %w", err)
	}
	defer adb.Close()
	adb.SetMaxOpenConns(1)
	adb.SetMaxIdleConns(0)
	adb.SetConnMaxLifetime(30 * time.Second)

	pingCtx, cancel := context.WithTimeout(context.Background(), defaultPingTimeout)
	defer cancel()
	if err := adb.PingContext(pingCtx); err != nil {
		return fmt.Errorf("ping postgres: %w", err)
	}
	var exists int
	if err := adb.QueryRow(`SELECT COUNT(1) FROM pg_database WHERE datname = $1`, dbName).Scan(&exists); err != nil {
		return fmt.Errorf("check database: %w", err)
	}
	if exists > 0 {
		return nil
	}
	rows, qerr := adb.Query(`SELECT datname FROM pg_database WHERE datistemplate = false ORDER BY 1`)
	avail := []string{}
	if qerr == nil {
		defer rows.Close()
		for rows.Next() {
			var n string
			if rows.Scan(&n) == nil {
				avail = append(avail, n)
			}
		}
	}
	return fmt.Errorf("database %s does not exist (account has no CREATEDB privilege); existing databases: %s", dbName, strings.Join(avail, ", "))
}

func (d *DB) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.db == nil {
		return nil
	}
	err := d.db.Close()
	d.db = nil
	return err
}

func (d *DB) Driver() string {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.driver
}

func (d *DB) Exec(query string, args ...any) (sql.Result, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.db.Exec(d.rewrite(query), args...)
}

// withTx 在一条事务里写完再提交。回调里不要再调用会自己开连接的方法。
func (d *DB) withTx(fn func(tx *sql.Tx) error) error {
	d.mu.RLock()
	db := d.db
	d.mu.RUnlock()
	if db == nil {
		return fmt.Errorf("db not open")
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

func (d *DB) txExec(tx *sql.Tx, query string, args ...any) (sql.Result, error) {
	return tx.Exec(d.rewrite(query), args...)
}

func (d *DB) Query(query string, args ...any) (*sql.Rows, error) {
	return d.QueryContext(context.Background(), query, args...)
}

// QueryContext 在 ctx 取消时停止查询并归还连接。列表接口用它跟浏览器断开对齐。
func (d *DB) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.db.QueryContext(ctx, d.rewrite(query), args...)
}

// WithConn 借出一条连接，用完关闭。advisory lock 必须跟会话走，不能还回连接池。
func (d *DB) WithConn(ctx context.Context, fn func(context.Context, *sql.Conn) error) error {
	if d == nil {
		return fmt.Errorf("db not open")
	}
	d.mu.RLock()
	db := d.db
	d.mu.RUnlock()
	if db == nil {
		return fmt.Errorf("db not open")
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	return fn(ctx, conn)
}

// TryAdvisoryLock 拿到会话级锁才返回 release。没拿到时 ok 为 false。
func (d *DB) TryAdvisoryLock(ctx context.Context, key string) (func(), bool, error) {
	if d == nil {
		return nil, false, fmt.Errorf("db not open")
	}
	d.mu.RLock()
	db := d.db
	d.mu.RUnlock()
	if db == nil {
		return nil, false, fmt.Errorf("db not open")
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, false, err
	}
	var ok bool
	if err := conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock(hashtext($1)::bigint)`, key).Scan(&ok); err != nil {
		conn.Close()
		return nil, false, err
	}
	if !ok {
		conn.Close()
		return nil, false, nil
	}
	release := func() {
		_, _ = conn.ExecContext(context.Background(), `SELECT pg_advisory_unlock(hashtext($1)::bigint)`, key)
		conn.Close()
	}
	return release, true, nil
}

func (d *DB) QueryRow(query string, args ...any) *sql.Row {
	return d.QueryRowContext(context.Background(), query, args...)
}

func (d *DB) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	if ctx == nil {
		ctx = context.Background()
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.db.QueryRowContext(ctx, d.rewrite(query), args...)
}

func (d *DB) rewrite(q string) string {
	if d.driver != "postgres" {
		return q
	}
	var b strings.Builder
	n := 0
	for i := 0; i < len(q); i++ {
		if q[i] == '?' {
			n++
			b.WriteString(fmt.Sprintf("$%d", n))
			continue
		}
		b.WriteByte(q[i])
	}
	return b.String()
}

func (d *DB) nowExpr() string {
	return "CURRENT_TIMESTAMP"
}
