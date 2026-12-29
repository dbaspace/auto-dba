package config

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"auto-dba/internal/secret"
)

type HostLogsConfig struct {
	PolicyFile string `yaml:"policy_file"`
}
type Config struct {
	HostLogs   HostLogsConfig     `yaml:"host_logs"`
	Nacos      NacosConfig        `yaml:"nacos"`
	App        AppConfig          `yaml:"app"`
	HTTP       HTTPConfig         `yaml:"http"`
	Frontend   FrontendConfig     `yaml:"frontend"` // 开发态 Vite；可放 Nacos，与后端端口一并管理
	Log        LogConfig          `yaml:"log"`
	DB         DBConfig           `yaml:"db"`
	Redis      RedisConfig        `yaml:"redis"` // 平台登录会话；生产放 Nacos，默认关闭不影响现网
	CDC        CDCConfig          `yaml:"cdc"`
	SlowlogBus SlowlogBusConfig   `yaml:"slowlog_bus"` // 平台慢日志总线，与 cdc.kafka_brokers 分开
	Migration  MigrationConfig    `yaml:"migration"`
	Flashback  FlashbackConfig    `yaml:"flashback"`
	Backup     BackupConfig       `yaml:"backup"`
	External   ExternalConfig     `yaml:"external"`
	Terminal   TerminalConfig     `yaml:"terminal"`
	Services   ServicesConfig     `yaml:"services"`
	Copilot    CopilotConfig      `yaml:"copilot"` // DBA Copilot；密钥放 Nacos，不读库表全局参数
	Notify     NotifyModuleConfig `yaml:"notify"`  // 通知渠道能力（飞书/企微/短信/电话/机器人）；密钥放 Nacos；不含邮件
	DNS        DNSConfig          `yaml:"dns"`     // 独立解析库；节点账号写入 Corefile
	Ticket     TicketConfig       `yaml:"ticket"`  // 工单申请页环境分组；不改实例登记的环境编码
	Gate       GateConfig         `yaml:"gate"`    // Git 仓库只读门禁令牌；不走个人访问令牌
}

// GateConfig 给 Git / Harness 调用 /api/v1/gates。令牌只读，不能改工单。
type GateConfig struct {
	Token string `yaml:"token"`
}

// TicketEnvGroup 申请页「生产 / 测试」与环境编码的对应关系。
type TicketEnvGroup struct {
	Code  string   `yaml:"code" json:"code"`
	Label string   `yaml:"label" json:"label"`
	Codes []string `yaml:"codes" json:"codes"`
}

// DDLTestReference 保留旧版跨租户引用的执行复核依据。
type DDLTestReference struct {
	TestTenantID          string   `yaml:"test_tenant_id"`
	TestDatabaseID        string   `yaml:"test_database_id"`
	ProductionTenantID    string   `yaml:"production_tenant_id"`
	ProductionDatabaseIDs []string `yaml:"production_database_ids"`
}

// TicketConfig 工单申请相关配置。EnvGroups 为空时申请页按编码规则归入生产/测试。
type TicketConfig struct {
	// 仅用于已提交的 ddl-reference-v1 工单。新生产 DDL 自动匹配，无需配置。
	DDLTestReferences []DDLTestReference `yaml:"ddl_test_references"`
	EnvGroups         []TicketEnvGroup   `yaml:"env_groups"`
}

// DNSConfig 解析库。DSN 给平台读写；节点账号只授予 hdns 需要的表。
type DNSConfig struct {
	DSN          string `yaml:"dsn"`
	NodeUser     string `yaml:"node_user"`
	NodePassword string `yaml:"node_password"`
	NodeDB       string `yaml:"node_db"`
}
type RedisConfig struct {
	Enabled              bool   `yaml:"enabled"`
	Addr                 string `yaml:"addr"`
	Password             string `yaml:"password"`
	DB                   int    `yaml:"db"`
	KeyPrefix            string `yaml:"key_prefix"`
	SessionTTLHours      int    `yaml:"session_ttl_hours"`      // 0 = 回退 app.jwt_ttl_hours
	SlidingExpire        bool   `yaml:"sliding_expire"`         // 已忽略：每个东八区自然日最多延长一次，超过 expire_at 未再访问则过期
	FailMode             string `yaml:"fail_mode"`              // closed | open；open=鉴权不强制 Redis（不推荐生产）
	MaxSessionsPerUser   int    `yaml:"max_sessions_per_user"`  // 0=不限制；1=新登录踢旧
	ReconcileIntervalMin int    `yaml:"reconcile_interval_min"` // 默认 5
}

// CopilotConfig DBA Copilot 上游（Cursor / OpenAI 兼容）。仅来自 YAML/Nacos。
type CopilotConfig struct {
	BaseURL  string `yaml:"base_url"`
	APIKey   string `yaml:"api_key"`
	Model    string `yaml:"model"`    // 单值 / 逗号列表 / JSON[{value,label}]，语义同 ParseModels
	Provider string `yaml:"provider"` // cursor | openai；空则按 base_url 识别
}

// FrontendConfig 前端开发服务（Vite）；生产静态资源不由此端口提供。
type FrontendConfig struct {
	DevHost string `yaml:"dev_host"` // 默认 127.0.0.1
	DevPort int    `yaml:"dev_port"` // 默认 5174；Nacos 可覆盖
}

// NacosConfig 本地引导：只写如何连配置中心，不含业务密钥正文。
// server_addr 支持逗号分隔多节点，单机与集群同一套客户端逻辑。
type NacosConfig struct {
	Enabled    bool   `yaml:"enabled"`
	ServerAddr string `yaml:"server_addr"` // 例 10.100.113.151:8848 或 a:8848,b:8848
	Namespace  string `yaml:"namespace"`   // Namespace ID；public 填 "" 或 public；autosql 填 UUID
	Group      string `yaml:"group"`
	DataID     string `yaml:"data_id"`
	Username   string `yaml:"username"`
	Password   string `yaml:"password"`
	// Watch 为 nil 时默认开启 ListenConfig；显式 false 关闭热更。
	Watch *bool `yaml:"watch"`
	// RestartOnListenChange 为 true 时，http.port/host 变更会 Exec 自重启。
	RestartOnListenChange bool `yaml:"restart_on_listen_change"`
}

// WatchEnabled 默认 true（未配置 watch 时开启监听）。
func (nc NacosConfig) WatchEnabled() bool {
	if nc.Watch == nil {
		return true
	}
	return *nc.Watch
}

// ServicesConfig 可拆分微服务地址（Pod 互通）。
type ServicesConfig struct {
	DbMonitor ServiceEndpoint `yaml:"db_monitor"`
}

// ServiceEndpoint 独立服务监听/发现配置。
// Mode:
//   - "" / "embed"：主进程内嵌（本地开发默认）
//   - "remote"：主进程反向代理到 URL（K8s/多 Pod）
//   - "off"：关闭监控 API
type ServiceEndpoint struct {
	Mode string `yaml:"mode"`
	URL  string `yaml:"url"`  // 例：http://auto-dba-db-monitor:8801
	Host string `yaml:"host"` // 独立进程监听
	Port int    `yaml:"port"` // 独立进程端口，默认 8801
}

type AppConfig struct {
	Name        string `yaml:"name"`
	RunMode     string `yaml:"run_mode"`
	JWTSecret   string `yaml:"jwt_secret"`
	JWTTTLHours int    `yaml:"jwt_ttl_hours"`
	// CryptoSecret 字段加密主密钥（实例密码等）；空则回退 JWTSecret（兼容旧部署）。
	CryptoSecret string `yaml:"crypto_secret"`
	// CryptoSecretPrevious 轮换窗口内的旧主密钥，Decrypt 仍可用。
	CryptoSecretPrevious string `yaml:"crypto_secret_previous"`
	// CryptoKeyID 写入 enc:v2 时的 kid，默认 k1。
	CryptoKeyID string `yaml:"crypto_key_id"`
}

type HTTPConfig struct {
	Host         string `yaml:"host"`
	Port         int    `yaml:"port"`
	ReadTimeout  int    `yaml:"read_timeout"`
	WriteTimeout int    `yaml:"write_timeout"`
	PidFile      string `yaml:"pid_file"`
	ServeStatic  bool   `yaml:"serve_static"`
	// PublicIPEcho 登录页用来查询当前网络公网出口的地址。
	PublicIPEcho string `yaml:"public_ip_echo"`
}

// DefaultPublicIPEcho 未配置时使用的公网地址回显。
const DefaultPublicIPEcho = "https://api.ipify.org?format=json"

type LogConfig struct {
	Level string `yaml:"level"`
}

type DBConfig struct {
	Driver             string `yaml:"driver"`
	DSN                string `yaml:"dsn"`
	MaxOpenConns       int    `yaml:"max_open_conns"`         // 默认 50；0 用默认
	MaxIdleConns       int    `yaml:"max_idle_conns"`         // 默认 10
	ConnMaxLifetimeSec int    `yaml:"conn_max_lifetime_sec"`  // 默认 1800
	ConnMaxIdleTimeSec int    `yaml:"conn_max_idle_time_sec"` // 默认 300
}

type CDCConfig struct {
	Enabled      bool   `yaml:"enabled"`
	DebeziumURL  string `yaml:"debezium_url"`
	KafkaBrokers string `yaml:"kafka_brokers"`
}

// SlowlogBusConfig 平台慢日志 Kafka。只配地址和可选的 SASL/TLS；主题名在代码里。
// 密码留在 Nacos，不进入日志。instances 为空表示地址配上后全部实例走 Kafka，用来灰度时填云实例 ID。
type SlowlogBusConfig struct {
	Brokers       string `yaml:"brokers"`
	SASLMechanism string `yaml:"sasl_mechanism"`
	Username      string `yaml:"username"`
	Password      string `yaml:"password"`
	TLS           bool   `yaml:"tls"`
	Instances     string `yaml:"instances"`
}

// Allows 表示这个云实例是否走 Kafka。地址为空则一律直接写库。
func (c SlowlogBusConfig) Allows(cloudID string) bool {
	if strings.TrimSpace(c.Brokers) == "" {
		return false
	}
	list := strings.TrimSpace(c.Instances)
	if list == "" {
		return true
	}
	for _, id := range strings.Split(list, ",") {
		if strings.TrimSpace(id) == strings.TrimSpace(cloudID) {
			return true
		}
	}
	return false
}

// LogLine 给启动日志用，不含密码。
func (c SlowlogBusConfig) LogLine() string {
	return fmt.Sprintf("brokers=%s sasl=%s tls=%t user_set=%t instances=%t",
		strings.TrimSpace(c.Brokers), strings.ToUpper(strings.TrimSpace(c.SASLMechanism)), c.TLS, strings.TrimSpace(c.Username) != "", strings.TrimSpace(c.Instances) != "")
}

// Key 用于判断连接参数是否变化。含密码，只留在内存里比较，不能打印。
func (c SlowlogBusConfig) Key() string {
	return strings.Join([]string{c.Brokers, c.SASLMechanism, c.Username, c.Password, fmt.Sprint(c.TLS)}, "\x00")
}

type MigrationConfig struct {
	Enabled     bool   `yaml:"enabled"`
	OSSEndpoint string `yaml:"oss_endpoint"`
}

type FlashbackConfig struct {
	WorkDir          string `yaml:"workdir"`
	ArchiveDir       string `yaml:"archive_dir"`
	MaxWALBytes      int64  `yaml:"max_wal_bytes"`
	TencentSecretID  string `yaml:"tencent_secret_id"`
	TencentSecretKey string `yaml:"tencent_secret_key"`
	TencentRegion    string `yaml:"tencent_region"`
}

// BackupConfig 备份控制面。
type BackupConfig struct {
	WorkDir         string `yaml:"workdir"`
	AllowEmbedded   bool   `yaml:"allow_embedded"` // 无 Agent 时是否允许平台本机执行 dump
	AgentArtifact   string `yaml:"agent_artifact"` // 平台侧 linux 制品，如 deploy/backup-agent/bin/backup-agent
	AgentRemoteDir  string `yaml:"agent_remote_dir"`
	AgentListenPort int    `yaml:"agent_listen_port"`
}

type ExternalConfig struct {
	DolphinSchedulerURL string `yaml:"dolphinscheduler_url"`
	StarRocksFEURL      string `yaml:"starrocks_fe_url"`
}

// SSHKeyProfile 按环境绑定的 SSH 私钥档案（Nacos terminal.ssh_key_profiles）。
type SSHKeyProfile struct {
	Name            string   `yaml:"name"`
	EnvCodes        []string `yaml:"env_codes"`
	SSHPrivateKey   string   `yaml:"ssh_private_key,omitempty"`
	SSHIdentityFile string   `yaml:"ssh_identity_file,omitempty"` // 本地路径或物化后路径
	// Fingerprint 物化后 PEM 的 SHA-256 hex（不入 YAML）
	Fingerprint string `yaml:"-"`
}

// TerminalConfig WebTTY / SSH 终端（迁入 neptune-terminal 精简核心）
type TerminalConfig struct {
	Enabled         bool   `yaml:"enabled"`
	SSHUser         string `yaml:"ssh_user"`
	SSHIdentityFile string `yaml:"ssh_identity_file"`
	// SSHPrivateKey Nacos/远程配置中的 PEM 或裸 Base64；Load 后物化为 ssh_identity_file，内存中清空
	SSHPrivateKey      string `yaml:"ssh_private_key,omitempty"`
	SSHInsecureHostKey bool   `yaml:"ssh_insecure_host_key"` // true：忽略 known_hosts（仅开发），等同 ssh_host_key_policy=insecure
	SSHHostKeyPolicy   string `yaml:"ssh_host_key_policy"`   // accept-new（默认）| strict | insecure
	SSHKnownHostsFile  string `yaml:"ssh_known_hosts_file"`  // 平台自管 known_hosts，默认 config/terminal/known_hosts
	ScriptsDir         string `yaml:"scripts_dir"`
	// MaxLifetimeSec 无输入且无输出时的空闲上限（秒），默认 1800。有键盘输入或终端输出会续期。
	MaxLifetimeSec int `yaml:"max_lifetime_sec"`
	// MaxAbsoluteSec 自会话创建起的最长存活（秒），默认 8 小时。到点即使仍在操作也断开。
	MaxAbsoluteSec int    `yaml:"max_absolute_sec"`
	StaticDir      string `yaml:"static_dir"`
	// SSHKeyProfiles 按实例 idc（环境 code）选用的私钥档案；未命中回退全局钥
	SSHKeyProfiles []SSHKeyProfile `yaml:"ssh_key_profiles,omitempty"`
	// SSHKeyFingerprint 物化后 PEM 的 SHA-256 hex（不入 YAML）；供热更 Diff 感知仅改密钥
	SSHKeyFingerprint string `yaml:"-"`
}

// ResolveSSHIdentity 按环境 code（实例 idc）返回 SSH 私钥路径；未命中档案则回退全局 ssh_identity_file。
func (t *TerminalConfig) ResolveSSHIdentity(envCode string) string {
	if t == nil {
		return ""
	}
	code := strings.ToLower(strings.TrimSpace(envCode))
	if code != "" {
		for i := range t.SSHKeyProfiles {
			p := &t.SSHKeyProfiles[i]
			for _, c := range p.EnvCodes {
				if strings.ToLower(strings.TrimSpace(c)) == code {
					if f := strings.TrimSpace(p.SSHIdentityFile); f != "" {
						return f
					}
					break
				}
			}
		}
	}
	return strings.TrimSpace(t.SSHIdentityFile)
}

func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	cfg := &Config{}
	if err := yaml.Unmarshal(b, cfg); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	applyNacosEnvOverrides(&cfg.Nacos)
	if cfg.Nacos.Enabled {
		boot := cfg.Nacos
		// 远程可能只改 http.port，Unmarshal 会把同段其它字段置零；先记下再回填
		localHTTP := cfg.HTTP
		localFE := cfg.Frontend
		content, err := fetchNacosConfig(boot)
		if err != nil {
			return nil, fmt.Errorf("nacos: %w", err)
		}
		if strings.TrimSpace(content) == "" {
			return nil, fmt.Errorf("nacos: data_id %q group %q 内容为空", boot.DataID, boot.Group)
		}
		if err := yaml.Unmarshal([]byte(content), cfg); err != nil {
			return nil, fmt.Errorf("nacos: parse yaml: %w%s", err, yamlSSHPrivateKeyHint(content, err))
		}
		// 远程 DataId 不应嵌套 nacos 引导；始终保留本地/环境变量引导
		cfg.Nacos = boot
		preserveHTTPFromLocal(&cfg.HTTP, localHTTP, content)
		preserveFrontendFromLocal(&cfg.Frontend, localFE)
	}
	applyDefaults(cfg, path)
	if err := materializeSSHPrivateKey(cfg, path); err != nil {
		return nil, err
	}
	if err := materializeSSHKeyProfiles(cfg, path); err != nil {
		return nil, err
	}
	logMaterializedSSHKeys(cfg)
	BindLive(cfg)
	PublishJWT(cfg.App.JWTSecret)
	SyncFieldCrypto(cfg)
	return cfg, nil
}

// FieldCrypto 字段加密用主密钥：优先 crypto_secret，否则 jwt_secret。
func (c *Config) FieldCrypto() string {
	if c == nil {
		return ""
	}
	return FieldCryptoFromApp(c.App)
}

// FieldCryptoFromApp 同 FieldCrypto，便于无 Config 指针处调用。
func FieldCryptoFromApp(app AppConfig) string {
	if s := strings.TrimSpace(app.CryptoSecret); s != "" {
		return s
	}
	return strings.TrimSpace(app.JWTSecret)
}

// SyncFieldCrypto 将 crypto 密钥环同步到 secret 包（启动与 Nacos 热更后调用）。
func SyncFieldCrypto(cfg *Config) {
	if cfg == nil {
		return
	}
	kid := strings.TrimSpace(cfg.App.CryptoKeyID)
	if kid == "" {
		kid = "k1"
	}
	secret.SetDefaultKeyID(kid)
	var prev []string
	if p := strings.TrimSpace(cfg.App.CryptoSecretPrevious); p != "" {
		prev = append(prev, p)
	}
	secret.SetPreviousSecrets(prev)
	if strings.TrimSpace(cfg.App.CryptoSecret) == "" && strings.TrimSpace(cfg.App.JWTSecret) != "" {
		log.Printf("config: app.crypto_secret 未设置，字段加密回退 jwt_secret；生产建议单独配置")
	}
}

func applyDefaults(cfg *Config, path string) {
	if cfg.HTTP.Host == "" {
		cfg.HTTP.Host = "0.0.0.0"
	}
	if cfg.HTTP.Port == 0 {
		cfg.HTTP.Port = 8800
	}
	if cfg.Frontend.DevHost == "" {
		cfg.Frontend.DevHost = "127.0.0.1"
	}
	if cfg.Frontend.DevPort <= 0 {
		cfg.Frontend.DevPort = 5174
	}
	if cfg.HTTP.ReadTimeout <= 0 {
		cfg.HTTP.ReadTimeout = 30
	}
	if cfg.HTTP.WriteTimeout <= 0 {
		// Copilot Cursor Agent 轮询最长约 180s，默认写超时需覆盖
		cfg.HTTP.WriteTimeout = 200
	}
	if strings.TrimSpace(cfg.HTTP.PublicIPEcho) == "" {
		cfg.HTTP.PublicIPEcho = DefaultPublicIPEcho
	}
	if strings.TrimSpace(cfg.DNS.NodeDB) == "" {
		cfg.DNS.NodeDB = "auto_dba_dns"
	}
	if strings.TrimSpace(cfg.DNS.NodeUser) == "" {
		cfg.DNS.NodeUser = "auto_dba_dns"
	}
	if cfg.App.JWTTTLHours <= 0 {
		cfg.App.JWTTTLHours = 24
	}
	if cfg.App.JWTSecret == "" {
		cfg.App.JWTSecret = "auto-dba-dev-secret"
	}
	if strings.TrimSpace(cfg.Redis.KeyPrefix) == "" {
		cfg.Redis.KeyPrefix = "autodba:"
	}
	if !strings.HasSuffix(cfg.Redis.KeyPrefix, ":") {
		cfg.Redis.KeyPrefix += ":"
	}
	fm := strings.ToLower(strings.TrimSpace(cfg.Redis.FailMode))
	if fm != "open" && fm != "closed" {
		cfg.Redis.FailMode = "closed"
	} else {
		cfg.Redis.FailMode = fm
	}
	if cfg.Redis.ReconcileIntervalMin <= 0 {
		cfg.Redis.ReconcileIntervalMin = 5
	}
	if strings.TrimSpace(cfg.App.CryptoKeyID) == "" {
		cfg.App.CryptoKeyID = "k1"
	}
	if cfg.DB.Driver == "" {
		cfg.DB.Driver = "postgres"
	}
	if cfg.DB.MaxOpenConns <= 0 {
		cfg.DB.MaxOpenConns = 50
	}
	if cfg.DB.MaxIdleConns <= 0 {
		cfg.DB.MaxIdleConns = 10
	}
	if cfg.DB.MaxIdleConns > cfg.DB.MaxOpenConns {
		cfg.DB.MaxIdleConns = cfg.DB.MaxOpenConns
	}
	if cfg.DB.ConnMaxLifetimeSec <= 0 {
		cfg.DB.ConnMaxLifetimeSec = 1800
	}
	if cfg.DB.ConnMaxIdleTimeSec <= 0 {
		cfg.DB.ConnMaxIdleTimeSec = 300
	}
	if cfg.Flashback.WorkDir == "" {
		cfg.Flashback.WorkDir = "/tmp/auto-dba-flashback"
	}
	if cfg.Flashback.MaxWALBytes <= 0 {
		cfg.Flashback.MaxWALBytes = 1 << 30
	}
	if cfg.Backup.WorkDir == "" {
		cfg.Backup.WorkDir = "/tmp/auto-dba-backup"
		// 未配置 backup 段时默认允许内嵌执行（开发友好）；生产请显式 allow_embedded: false + Agent
		cfg.Backup.AllowEmbedded = true
	}
	if cfg.Backup.AgentRemoteDir == "" {
		cfg.Backup.AgentRemoteDir = "/home/sysadmin/auto-dba/platform-agent"
	}
	if cfg.Backup.AgentListenPort <= 0 {
		cfg.Backup.AgentListenPort = 8090
	}
	if cfg.Backup.AgentArtifact == "" {
		// 优先新名，构建脚本同时产出 platform-agent 与 backup-agent
		cfg.Backup.AgentArtifact = "deploy/backup-agent/bin/platform-agent"
	}
	if v := strings.TrimSpace(os.Getenv("FLASHBACK_TENCENT_SECRET_ID")); v != "" {
		cfg.Flashback.TencentSecretID = v
	}
	if v := strings.TrimSpace(os.Getenv("FLASHBACK_TENCENT_SECRET_KEY")); v != "" {
		cfg.Flashback.TencentSecretKey = v
	}
	if v := strings.TrimSpace(os.Getenv("FLASHBACK_TENCENT_REGION")); v != "" {
		cfg.Flashback.TencentRegion = v
	}
	applyDbMonitorServiceDefaults(cfg)
	applyTerminalDefaults(cfg, path)
	applyHTTPPortEnv(cfg)
}

// applyHTTPPortEnv 让本机自测用 AUTO_DBA_HTTP_PORT 覆盖配置和 Nacos 里的 http.port。
// 8800 留给日常开发进程，自测不要占用。
func applyHTTPPortEnv(cfg *Config) {
	if cfg == nil {
		return
	}
	v := strings.TrimSpace(os.Getenv("AUTO_DBA_HTTP_PORT"))
	if v == "" {
		return
	}
	p, err := strconv.Atoi(v)
	if err != nil || p <= 0 || p > 65535 {
		log.Printf("config: 忽略无效的 AUTO_DBA_HTTP_PORT=%q", v)
		return
	}
	cfg.HTTP.Port = p
}

func applyDbMonitorServiceDefaults(cfg *Config) {
	ep := &cfg.Services.DbMonitor
	if ep.Host == "" {
		ep.Host = "0.0.0.0"
	}
	if ep.Port <= 0 {
		ep.Port = 8801
	}
	if v := strings.TrimSpace(os.Getenv("AUTO_DBA_DB_MONITOR_URL")); v != "" {
		ep.URL = v
	}
	if v := strings.TrimSpace(os.Getenv("AUTO_DBA_DB_MONITOR_MODE")); v != "" {
		ep.Mode = strings.ToLower(v)
	}
	if v := strings.TrimSpace(os.Getenv("AUTO_DBA_DB_MONITOR_PORT")); v != "" {
		if p, err := strconv.Atoi(v); err == nil && p > 0 {
			ep.Port = p
		}
	}
	mode := strings.ToLower(strings.TrimSpace(ep.Mode))
	if mode == "" {
		if strings.TrimSpace(ep.URL) != "" {
			mode = "remote"
		} else {
			mode = "embed"
		}
	}
	ep.Mode = mode
}

// DbMonitorRemoteURL 主服务应反向代理的监控服务根地址；空表示不走远端。
func (c *Config) DbMonitorRemoteURL() string {
	if c == nil {
		return ""
	}
	ep := c.Services.DbMonitor
	if strings.ToLower(strings.TrimSpace(ep.Mode)) != "remote" {
		return ""
	}
	return strings.TrimRight(strings.TrimSpace(ep.URL), "/")
}

// DbMonitorListenAddr 独立监控进程监听地址。
func (c *Config) DbMonitorListenAddr() string {
	if c == nil {
		return "0.0.0.0:8801"
	}
	ep := c.Services.DbMonitor
	host := ep.Host
	if host == "" {
		host = "0.0.0.0"
	}
	port := ep.Port
	if port <= 0 {
		port = 8801
	}
	return fmt.Sprintf("%s:%d", host, port)
}

func applyTerminalDefaults(cfg *Config, configPath string) {
	root := repoRootFromConfigPath(configPath)
	t := &cfg.Terminal
	if t.SSHUser == "" {
		t.SSHUser = "sysadmin"
	}
	if t.ScriptsDir == "" {
		t.ScriptsDir = filepath.Join(root, "scripts", "terminal")
	}
	if t.StaticDir == "" {
		t.StaticDir = filepath.Join(root, "assets", "terminal")
	}
	if t.MaxLifetimeSec <= 0 {
		t.MaxLifetimeSec = 1800
	}
	if t.MaxAbsoluteSec <= 0 {
		t.MaxAbsoluteSec = 8 * 3600
	}
	if t.MaxAbsoluteSec < t.MaxLifetimeSec {
		t.MaxAbsoluteSec = t.MaxLifetimeSec
	}
	if t.SSHIdentityFile == "" {
		t.SSHIdentityFile = filepath.Join(root, "config", "terminal", "id_rsa")
	}
	if t.SSHKnownHostsFile == "" {
		t.SSHKnownHostsFile = filepath.Join(root, "config", "terminal", "known_hosts")
	}
	t.SSHHostKeyPolicy = strings.ToLower(strings.TrimSpace(t.SSHHostKeyPolicy))
	if t.SSHInsecureHostKey {
		t.SSHHostKeyPolicy = "insecure"
	}
	switch t.SSHHostKeyPolicy {
	case "accept-new", "strict", "insecure":
	default:
		t.SSHHostKeyPolicy = "accept-new"
	}
}
