package ticketver

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"auto-dba/internal/dbmig"
)

const (
	ConclusionMissing     = "未提交"
	ConclusionPending     = "已提交未执行"
	ConclusionPartial     = "部分执行"
	ConclusionDone        = "已执行"
	ConclusionHistoryDone = "历史已执行"
)

var (
	blockComment = regexp.MustCompile(`(?s)/\*.*?\*/`)
	lineComment  = regexp.MustCompile(`(?m)--[^\n]*`)
	identToken   = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*`)
)

// RawSHA 认出同一份提交文本。
func RawSHA(sql string) string {
	sum := sha256.Sum256([]byte(sql))
	return hex.EncodeToString(sum[:])
}

// LogicalSHA 把 DDL 模板收成与分片个数无关的结构版本。非 DDL 返回空。
func LogicalSHA(issueType, sql, needRollback string) string {
	if !strings.EqualFold(strings.TrimSpace(issueType), "ddl") {
		return ""
	}
	dbPrefix, tablePrefix, shardDB, shardTable := shardPrefixes(needRollback)
	norm := normalizeSQL(sql)
	if shardDB || shardTable {
		norm = rewriteIdents(norm, shardDB, dbPrefix, shardTable, tablePrefix)
	}
	payload := norm + "\n" + strings.ToLower(dbPrefix) + "\n" + strings.ToLower(tablePrefix)
	sum := sha256.Sum256([]byte(payload))
	return hex.EncodeToString(sum[:])
}

// CanonicalTarget 稳定序列化目标，只改说明时不因此增版。
func CanonicalTarget(instanceID, domain, databaseID, dbName, needRollback string) string {
	snap := map[string]any{
		"instance_id":        strings.TrimSpace(instanceID),
		"domain":             strings.TrimSpace(domain),
		"database_id":        strings.TrimSpace(databaseID),
		"db_name":            strings.TrimSpace(dbName),
		"shard_db":           false,
		"shard_db_prefix":    "",
		"shard_table":        false,
		"shard_table_prefix": "",
		"data_source_ids":    []string{},
	}
	var extra struct {
		ShardDB          bool     `json:"shard_db"`
		ShardDBPrefix    string   `json:"shard_db_prefix"`
		ShardTable       bool     `json:"shard_table"`
		ShardTablePrefix string   `json:"shard_table_prefix"`
		DataSourceIDs    []string `json:"data_source_ids"`
		DataSources      []struct {
			InstanceID string `json:"instance_id"`
		} `json:"data_sources"`
	}
	if json.Unmarshal([]byte(strings.TrimSpace(needRollback)), &extra) == nil {
		snap["shard_db"] = extra.ShardDB
		snap["shard_db_prefix"] = strings.TrimSpace(extra.ShardDBPrefix)
		snap["shard_table"] = extra.ShardTable
		snap["shard_table_prefix"] = strings.TrimSpace(extra.ShardTablePrefix)
		ids := append([]string{}, extra.DataSourceIDs...)
		for _, s := range extra.DataSources {
			if id := strings.TrimSpace(s.InstanceID); id != "" {
				ids = append(ids, id)
			}
		}
		sort.Strings(ids)
		out := ids[:0]
		prev := ""
		for _, id := range ids {
			if id == "" || id == prev {
				continue
			}
			out = append(out, id)
			prev = id
		}
		snap["data_source_ids"] = out
	}
	b, _ := json.Marshal(snap)
	return string(b)
}

// SkipForLandedRevision 另一张单已经在该物理库落地同一逻辑版本时，新单跳过该库。
// 本单重试已经执行过该库时不整库跳过，失败语句仍按原重试规则继续。
func SkipForLandedRevision(retrySeen, hasRevision bool) bool {
	return hasRevision && !retrySeen
}

// ReleaseConclusion 根据测试是否已执行、生产有没有工单和落地记录给出上线结论。
// historical 表示两边都是上线前的已执行工单，且没有落地记录。
func ReleaseConclusion(prodTicket bool, revCount, scope int, historical bool) string {
	if !prodTicket {
		return ConclusionMissing
	}
	if historical && revCount == 0 {
		return ConclusionHistoryDone
	}
	if revCount == 0 || scope == 0 {
		return ConclusionPending
	}
	if revCount < scope {
		return ConclusionPartial
	}
	return ConclusionDone
}

// AdjacentDiff 只列出相邻两版里不同的行，过长时截断。
func AdjacentDiff(prev, next string) string {
	a := strings.Split(prev, "\n")
	b := strings.Split(next, "\n")
	n := len(a)
	if len(b) > n {
		n = len(b)
	}
	var lines []string
	for i := 0; i < n && len(lines) < 80; i++ {
		left, right := "", ""
		if i < len(a) {
			left = a[i]
		}
		if i < len(b) {
			right = b[i]
		}
		if left == right {
			continue
		}
		if left != "" {
			lines = append(lines, "- "+left)
		}
		if right != "" && len(lines) < 80 {
			lines = append(lines, "+ "+right)
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return strings.Join(lines, "\n")
}

func shardPrefixes(needRollback string) (dbPrefix, tablePrefix string, shardDB, shardTable bool) {
	var extra struct {
		ShardDB          bool   `json:"shard_db"`
		ShardDBPrefix    string `json:"shard_db_prefix"`
		ShardTable       bool   `json:"shard_table"`
		ShardTablePrefix string `json:"shard_table_prefix"`
	}
	if json.Unmarshal([]byte(strings.TrimSpace(needRollback)), &extra) != nil {
		return "", "", false, false
	}
	if extra.ShardDB {
		dbPrefix = strings.TrimSpace(extra.ShardDBPrefix)
		shardDB = dbPrefix != ""
	}
	if extra.ShardTable {
		tablePrefix = strings.TrimSpace(extra.ShardTablePrefix)
		shardTable = tablePrefix != ""
	}
	return dbPrefix, tablePrefix, shardDB, shardTable
}

func normalizeSQL(sql string) string {
	s := blockComment.ReplaceAllString(sql, " ")
	s = lineComment.ReplaceAllString(s, " ")
	s = stripIdentQuotes(s)
	var b strings.Builder
	prevSpace := true
	for _, r := range strings.ToLower(s) {
		if unicode.IsSpace(r) {
			if prevSpace {
				continue
			}
			b.WriteByte(' ')
			prevSpace = true
			continue
		}
		prevSpace = false
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

func stripIdentQuotes(s string) string {
	var b strings.Builder
	inSingle := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\'' && !inSingle {
			inSingle = true
			b.WriteByte(c)
			continue
		}
		if c == '\'' && inSingle {
			inSingle = false
			b.WriteByte(c)
			continue
		}
		if inSingle {
			b.WriteByte(c)
			continue
		}
		if c == '`' || c == '"' {
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}

func rewriteIdents(sql string, shardDB bool, dbPrefix string, shardTable bool, tablePrefix string) string {
	dbPrefix = strings.ToLower(dbPrefix)
	tablePrefix = strings.ToLower(tablePrefix)
	return identToken.ReplaceAllStringFunc(sql, func(tok string) string {
		logical, grouped := dbmig.ShardLogicalName(tok)
		if !grouped {
			return tok
		}
		low := strings.ToLower(tok)
		if shardDB && dbPrefix != "" && strings.HasPrefix(low, dbPrefix) {
			return strings.ToLower(logical)
		}
		if shardTable && tablePrefix != "" && strings.HasPrefix(low, tablePrefix) {
			return strings.ToLower(logical)
		}
		return tok
	})
}
