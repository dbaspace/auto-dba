package redisquery

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"auto-dba/internal/rediscmd"
)

// PATExportDenied 是 PAT 固定拒绝的导出和复制命令，即使以后被标成只读也不放行。
func PATExportDenied(command string) bool {
	parts, err := rediscmd.SplitArgs(command)
	if err != nil || len(parts) == 0 {
		return false
	}
	switch strings.ToUpper(parts[0]) {
	case "COPY", "DUMP", "MIGRATE", "RESTORE", "BGSAVE":
		return true
	default:
		return false
	}
}

// PATDangerDenied 是 PAT 固定拒绝的危险命令。返回命令名。
// 与查询页的检查分开：以后查询页放宽时，PAT 仍拒绝这份名单，包含 KEYS。
func PATDangerDenied(command string) (string, bool) {
	parts, err := rediscmd.SplitArgs(command)
	if err != nil || len(parts) == 0 {
		return "", false
	}
	cmd := strings.ToUpper(parts[0])
	if rediscmd.IsDangerousCommand(cmd) {
		return cmd, true
	}
	return "", false
}

// PATFullScanDenied 拒绝没有具体前缀的 SCAN。
// 不写 MATCH、MATCH 为空，或模式以 *、?、[ 开头（如 *、?*）都拒绝。
// SCAN 0 MATCH user: COUNT 100 这种带字面前缀的仍允许。HSCAN、SSCAN、ZSCAN、HKEYS 不在此列。
func PATFullScanDenied(command string) bool {
	parts, err := rediscmd.SplitArgs(command)
	if err != nil || len(parts) == 0 {
		return false
	}
	if !strings.EqualFold(parts[0], "SCAN") {
		return false
	}
	match, ok := lastScanMatch(parts)
	if !ok || !scanMatchHasPrefix(match) {
		return true
	}
	return false
}

func lastScanMatch(parts []string) (string, bool) {
	found := false
	match := ""
	for i := 1; i+1 < len(parts); i++ {
		if strings.EqualFold(parts[i], "MATCH") {
			found = true
			match = parts[i+1]
		}
	}
	return match, found
}

func scanMatchHasPrefix(pattern string) bool {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" {
		return false
	}
	c := pattern[0]
	if c == '\\' {
		return len(pattern) > 1
	}
	return c != '*' && c != '?' && c != '['
}

// CheckQueryCommand 在连接 Redis 之前判断查询页能否执行该命令。
// 危险命令、写命令和目录外命令在这里拒绝。
func CheckQueryCommand(command string) error {
	parts, err := rediscmd.SplitArgs(command)
	if err != nil {
		return fmt.Errorf("命令解析失败: %v", err)
	}
	if len(parts) == 0 {
		return fmt.Errorf("命令不能为空")
	}
	cmd := strings.ToUpper(parts[0])
	if rediscmd.IsDangerousCommand(cmd) {
		return fmt.Errorf("禁止执行危险命令: %s", cmd)
	}
	switch cmd {
	case "GET", "INFO", "SCAN":
		return nil
	}
	meta := rediscmd.Lookup(cmd)
	if meta == nil || !strings.EqualFold(meta.CRUD, "read") {
		return fmt.Errorf("查询仅允许只读命令")
	}
	if err := rediscmd.CheckReadSubcommand(cmd, parts[1:]); err != nil {
		return err
	}
	argc := len(parts) - 1
	if argc < meta.MinArgs {
		return fmt.Errorf("%s 至少需要 %d 个参数（当前 %d）", meta.Name, meta.MinArgs, argc)
	}
	return nil
}

func capScanCount(parts []string) []string {
	out := append([]string(nil), parts...)
	for i := 0; i+1 < len(out); i++ {
		if !strings.EqualFold(out[i], "COUNT") {
			continue
		}
		n, err := strconv.ParseInt(out[i+1], 10, 64)
		if err == nil && n > 1000 {
			out[i+1] = "1000"
		}
	}
	return out
}

func execRead(ctx context.Context, client *redis.Client, parts []string, start time.Time) (*Result, error) {
	cmd := strings.ToUpper(parts[0])
	switch cmd {
	case "HSCAN", "SSCAN", "ZSCAN":
		parts = capScanCount(parts)
	}
	args := make([]any, len(parts))
	for i, p := range parts {
		args[i] = p
	}
	val, err := client.Do(ctx, args...).Result()
	if err == redis.Nil {
		return resultRaw([]string{"result"}, [][]any{{nil}}, start, "nil"), nil
	}
	if err != nil {
		return nil, err
	}
	return formatDoResult(val, start), nil
}
