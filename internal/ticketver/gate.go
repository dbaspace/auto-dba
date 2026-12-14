package ticketver

import (
	"strings"

	"auto-dba/internal/dbmig"
)

const (
	ConclusionNoDDL    = "无DDL"
	ConclusionUnscoped = "未指定检查范围"

	ExpectExecuted = "executed"
	ExpectApproved = "approved"

	ShapeExact              = "exact"
	ShapeShardDBTable       = "shard_db_table"
	ShapeShardDB            = "shard_db"
	ShapeSingleDBMultiTable = "single_db_multi_table"
)

// QueryShape 是调用方声明的源端或目标形态。Kind 为空时沿用工单自己的分片设置。
type QueryShape struct {
	Kind        string
	DBPrefix    string
	TablePrefix string
	FixedTable  string
	DBName      string
}

// GateRequest 是 Git 仓库传来的门禁查询。
type GateRequest struct {
	TicketNo       string
	LogicalSHA     string
	DBName         string
	DBPrefix       string
	TablePrefix    string
	TargetDB       string
	TargetTable    string
	ReleaseVersion string
	Expect         string
	Source         QueryShape
	Target         QueryShape
	EnvCodes       []string
}

// EarlyResult 是还没对照工单就能决定的结果。
type EarlyResult struct {
	Blocking   bool
	Conclusion string
	Message    string
}

// NormalizeExpect 空值和无法识别的值都按公共 release 的已执行检查。
func NormalizeExpect(expect string) string {
	if strings.EqualFold(strings.TrimSpace(expect), ExpectApproved) {
		return ExpectApproved
	}
	return ExpectExecuted
}

// NormalizeShape 把中文或英文形态收成固定取值。无法识别时返回空，表示沿用工单设置。
func NormalizeShape(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case ShapeExact, "指定库":
		return ShapeExact
	case ShapeShardDBTable, "分库分表", "多库多分表", "目标多库多分表":
		return ShapeShardDBTable
	case ShapeShardDB, "分库单表", "目标分库单表":
		return ShapeShardDB
	case ShapeSingleDBMultiTable, "单库多分表", "目标单库多分表":
		return ShapeSingleDBMultiTable
	default:
		return ""
	}
}

// HasDDLScope 是否指定了工单、逻辑 SHA 或库/前缀。只有形态、没有范围不算。
func (r GateRequest) HasDDLScope() bool {
	for _, s := range []string{r.TicketNo, r.LogicalSHA, r.DBName, r.DBPrefix, r.TablePrefix, r.TargetDB, r.TargetTable} {
		if strings.TrimSpace(s) != "" {
			return true
		}
	}
	return false
}

// EarlyGate 处理两种不查工单的情况：标明当前版本且没有 DDL 范围则放行；范围和版本都没有则挡住。
// 已经带了 DDL 范围时返回 false，版本号不能改结论。
func EarlyGate(r GateRequest) (EarlyResult, bool) {
	if r.HasDDLScope() {
		return EarlyResult{}, false
	}
	version := strings.TrimSpace(r.ReleaseVersion)
	if version != "" {
		msg := "当前版本无 DDL：" + version
		return EarlyResult{Blocking: false, Conclusion: ConclusionNoDDL, Message: msg}, true
	}
	return EarlyResult{Blocking: true, Conclusion: ConclusionUnscoped, Message: "未指定检查范围"}, true
}

// ItemBlocking 按 expect 决定这一条是否挡住发布。
// expect=approved 只要求工单在且当前 SQL 版本已审；已执行和历史已执行不挡。
// 没对上工单时两种 expect 都挡。版本号不参与这里的判断。
func ItemBlocking(expect, conclusion, reviewStatus, ticketStatus string, foundTicket bool) bool {
	switch conclusion {
	case ConclusionNoDDL:
		return false
	case ConclusionUnscoped:
		return true
	}
	if !foundTicket {
		return true
	}
	if NormalizeExpect(expect) == ExpectApproved {
		if strings.EqualFold(strings.TrimSpace(ticketStatus), "rejected") {
			return true
		}
		if conclusion == ConclusionDone || conclusion == ConclusionHistoryDone {
			return false
		}
		return !strings.EqualFold(strings.TrimSpace(reviewStatus), "approved")
	}
	switch conclusion {
	case ConclusionMissing, ConclusionPending, ConclusionPartial:
		return true
	default:
		return false
	}
}

// GateMessage 拼进流水线日志的一句中文。
func GateMessage(conclusion, ticketNo, releaseVersion string, done, scope int, shapeMismatch, rejected, unreviewed bool) string {
	no := strings.TrimSpace(ticketNo)
	switch {
	case conclusion == ConclusionNoDDL:
		return "当前版本无 DDL：" + strings.TrimSpace(releaseVersion)
	case conclusion == ConclusionUnscoped:
		return "未指定检查范围"
	case strings.TrimSpace(ticketNo) == "" && conclusion == ConclusionMissing:
		return "工单不存在"
	case shapeMismatch:
		return withNo("前缀对不上", no)
	case rejected:
		return withNo("工单已驳回", no)
	case unreviewed:
		return withNo("SQL 版本未审", no)
	case conclusion == ConclusionMissing:
		return withNo("生产未提交", no)
	case conclusion == ConclusionPending:
		return withNo("生产已提交未执行", no)
	case conclusion == ConclusionPartial:
		return withNo("生产部分执行", no) + " " + itoa(done) + "/" + itoa(scope)
	case conclusion == ConclusionDone:
		return withNo("生产已执行", no)
	case conclusion == ConclusionHistoryDone:
		return withNo("生产历史已执行", no)
	default:
		return withNo(conclusion, no)
	}
}

func withNo(label, no string) string {
	if no == "" {
		return label
	}
	return label + "：" + no
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	neg := n < 0
	if neg {
		n = -n
	}
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

// Filled 用工单上的分片前缀补调用方没写的前缀。Kind 仍以调用方为准。
func (s QueryShape) Filled(needRollback string) QueryShape {
	dbPrefix, tablePrefix, _, _ := shardPrefixes(needRollback)
	if strings.TrimSpace(s.DBPrefix) == "" {
		s.DBPrefix = dbPrefix
	}
	if strings.TrimSpace(s.TablePrefix) == "" {
		s.TablePrefix = tablePrefix
	}
	s.Kind = NormalizeShape(s.Kind)
	s.DBPrefix = strings.TrimSpace(s.DBPrefix)
	s.TablePrefix = strings.TrimSpace(s.TablePrefix)
	s.FixedTable = strings.TrimSpace(s.FixedTable)
	s.DBName = strings.TrimSpace(s.DBName)
	return s
}

// ShapeFromRollback 把工单自己的分片设置收成形态。
func ShapeFromRollback(needRollback string) QueryShape {
	dbPrefix, tablePrefix, shardDB, shardTable := shardPrefixes(needRollback)
	kind := ShapeExact
	switch {
	case shardDB && shardTable:
		kind = ShapeShardDBTable
	case shardDB:
		kind = ShapeShardDB
	case shardTable:
		kind = ShapeSingleDBMultiTable
	}
	return QueryShape{Kind: kind, DBPrefix: dbPrefix, TablePrefix: tablePrefix}
}

// SameChange 按源端和目标各自的形态判断是不是同一次结构变更。
// 前缀对不上语句里的名字时返回 false，调用方标未提交。
func SameChange(sourceSQL string, source QueryShape, targetSQL string, target QueryShape) bool {
	left, okL := CanonicalSQL(sourceSQL, source)
	right, okR := CanonicalSQL(targetSQL, target)
	if !okL || !okR {
		return false
	}
	left, right, ok := alignTables(left, right, source, target)
	if !ok {
		return false
	}
	return left == right
}

// ShapeApplies 调用方给了形态时，前缀必须出现在语句里。
func ShapeApplies(sql string, shape QueryShape) bool {
	_, ok := CanonicalSQL(sql, shape)
	return ok
}

// CanonicalSQL 按形态改写标识符。第二返回值表示前缀是否对得上。
func CanonicalSQL(sql string, shape QueryShape) (string, bool) {
	shape.Kind = NormalizeShape(shape.Kind)
	norm := normalizeSQL(sql)
	switch shape.Kind {
	case "", ShapeExact:
		return norm, true
	case ShapeShardDBTable:
		if shape.DBPrefix == "" || shape.TablePrefix == "" {
			return norm, false
		}
		if !prefixHit(norm, shape.DBPrefix) || !prefixHit(norm, shape.TablePrefix) {
			return norm, false
		}
		return rewriteIdents(norm, true, shape.DBPrefix, true, shape.TablePrefix), true
	case ShapeShardDB:
		if shape.DBPrefix == "" || !prefixHit(norm, shape.DBPrefix) {
			return norm, false
		}
		rewritten := rewriteIdents(norm, true, shape.DBPrefix, false, "")
		if shape.FixedTable != "" && !tableMentioned(norm, shape.FixedTable) {
			return rewritten, false
		}
		return rewritten, true
	case ShapeSingleDBMultiTable:
		if shape.TablePrefix == "" || !prefixHit(norm, shape.TablePrefix) {
			return norm, false
		}
		return rewriteIdents(norm, false, "", true, shape.TablePrefix), true
	default:
		return norm, true
	}
}

func alignTables(source, target string, src, dst QueryShape) (string, string, bool) {
	src.Kind = NormalizeShape(src.Kind)
	dst.Kind = NormalizeShape(dst.Kind)
	if src.Kind == ShapeShardDBTable && dst.Kind == ShapeShardDB && dst.FixedTable != "" {
		aligned, n := replaceCorrespondingTables(source, dst.FixedTable)
		if n == 0 {
			return source, target, false
		}
		return aligned, target, true
	}
	return source, target, true
}

func prefixHit(normSQL, prefix string) bool {
	prefix = strings.ToLower(strings.TrimSpace(prefix))
	if prefix == "" {
		return false
	}
	hit := false
	identToken.ReplaceAllStringFunc(normSQL, func(tok string) string {
		if strings.HasPrefix(tok, prefix) {
			hit = true
		}
		return tok
	})
	return hit
}

func tableMentioned(normSQL, table string) bool {
	table = strings.ToLower(strings.TrimSpace(table))
	if table == "" {
		return false
	}
	hit := false
	identToken.ReplaceAllStringFunc(normSQL, func(tok string) string {
		if tableCorresponds(tok, table) {
			hit = true
		}
		logical, grouped := shardLogical(tok)
		if grouped && tableCorresponds(logical, table) {
			hit = true
		}
		return tok
	})
	return hit
}

func replaceCorrespondingTables(sql, table string) (string, int) {
	table = strings.ToLower(strings.TrimSpace(table))
	n := 0
	out := identToken.ReplaceAllStringFunc(sql, func(tok string) string {
		if tableCorresponds(tok, table) {
			n++
			return table
		}
		return tok
	})
	return out, n
}

func tableCorresponds(logical, target string) bool {
	logical = strings.ToLower(strings.TrimSpace(logical))
	target = strings.ToLower(strings.TrimSpace(target))
	if logical == "" || target == "" {
		return false
	}
	if logical == target || logical == target+"_" {
		return true
	}
	return strings.TrimRight(logical, "_") == target
}

func shardLogical(tok string) (string, bool) {
	return dbmig.ShardLogicalName(tok)
}
