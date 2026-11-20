package cdc

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

type SchemaDiffColumn struct {
	Name     string `json:"name"`
	PGType   string `json:"pg_type"`
	SRType   string `json:"sr_type"`
	Selected bool   `json:"selected"`
	Nullable bool   `json:"is_nullable,omitempty"`
	Primary  bool   `json:"is_primary_key,omitempty"`
	// 分表组时：含该列的源表数 / 源表总数 / 缺该列的源表
	ShardPresent int      `json:"shard_present_count,omitempty"`
	ShardTotal   int      `json:"shard_total_count,omitempty"`
	ShardMissing []string `json:"shard_missing_tables,omitempty"`
	// 源端定义：带长度的类型、非空、默认值表达式、注释。旧任务没有这些字段时按可空、无默认值、无注释处理。
	PGTypeFull string `json:"pg_type_full,omitempty"`
	NotNull    bool   `json:"not_null,omitempty"`
	PGDefault  string `json:"pg_default,omitempty"`
	Comment    string `json:"comment,omitempty"`
	// 展示用：按当前 SR 类型算出的默认值和说明。
	SRDefault string `json:"sr_default,omitempty"`
	Note      string `json:"note,omitempty"`
}

type SchemaDiffItem struct {
	TargetTable  string             `json:"target_table"`
	SourceTables []string           `json:"source_tables"`
	ColumnsToAdd []SchemaDiffColumn `json:"columns_to_add"`
	Warnings     []string           `json:"warnings,omitempty"`
	Error        string             `json:"error,omitempty"`
}

func MapPGTypeToSR(dataType string) string {
	dt := strings.ToLower(strings.TrimSpace(dataType))
	switch {
	case strings.Contains(dt, "int8"), strings.Contains(dt, "bigint"):
		return "BIGINT"
	case strings.Contains(dt, "int4"), dt == "int", strings.Contains(dt, "integer"):
		return "INT"
	case strings.Contains(dt, "int2"), strings.Contains(dt, "smallint"):
		return "SMALLINT"
	case strings.Contains(dt, "bool"):
		return "BOOLEAN"
	case strings.Contains(dt, "float8"), strings.Contains(dt, "double"):
		return "DOUBLE"
	case strings.Contains(dt, "float4"), dt == "real":
		return "FLOAT"
	case strings.Contains(dt, "numeric"), strings.Contains(dt, "decimal"):
		return "DECIMAL(38,10)"
	case strings.Contains(dt, "timestamp"):
		return "DATETIME"
	case dt == "date":
		return "DATE"
	case strings.Contains(dt, "json"):
		return "JSON"
	default:
		return "STRING"
	}
}

// MapPGColumnToSR 在 MapPGTypeToSR 基础上用列的精度和长度细化类型。
func MapPGColumnToSR(c ColumnInfo) string {
	dt := strings.ToLower(strings.TrimSpace(c.DataType))
	switch {
	case (strings.Contains(dt, "numeric") || strings.Contains(dt, "decimal")) && c.Precision > 0:
		p := c.Precision
		if p > 38 {
			p = 38
		}
		s := c.Scale
		if s > p {
			s = p
		}
		return fmt.Sprintf("DECIMAL(%d,%d)", p, s)
	case (dt == "varchar" || dt == "character varying") && c.CharMaxLen > 0:
		// 与初始化建表一致：varchar(n) 按 UTF-8 扩为 3 倍，上限 65533。
		return srVarcharLen(c.CharMaxLen, true)
	case (dt == "bpchar" || strings.Contains(dt, "char")) && c.CharMaxLen > 0 && c.CharMaxLen <= 65533:
		return fmt.Sprintf("VARCHAR(%d)", c.CharMaxLen)
	case dt == "bytea":
		return "VARBINARY"
	}
	return MapPGTypeToSR(c.DataType)
}

// DiffShardColumns 对分表组取列并集后减去 SR 已有列。所有源表都有的列默认勾选；
// 只在部分源表存在的列带上分表统计且不勾选。单表时等同 DiffPGMinusSR。
func DiffShardColumns(sources []string, groups [][]ColumnInfo, srNames []string) []SchemaDiffColumn {
	if len(groups) <= 1 {
		var cols []ColumnInfo
		if len(groups) == 1 {
			cols = groups[0]
		}
		return DiffPGMinusSR(cols, srNames)
	}
	var union []ColumnInfo
	seen := map[string]int{}
	present := map[string]map[int]struct{}{}
	for gi, g := range groups {
		for _, c := range g {
			k := strings.ToLower(strings.TrimSpace(c.Name))
			if k == "" {
				continue
			}
			if _, ok := seen[k]; !ok {
				seen[k] = len(union)
				union = append(union, c)
			} else {
				mergeShardColumn(&union[seen[k]], c)
			}
			if present[k] == nil {
				present[k] = map[int]struct{}{}
			}
			present[k][gi] = struct{}{}
		}
	}
	out := DiffPGMinusSR(union, srNames)
	for i := range out {
		k := strings.ToLower(out[i].Name)
		hit := present[k]
		if len(hit) >= len(groups) {
			continue
		}
		out[i].ShardPresent = len(hit)
		out[i].ShardTotal = len(groups)
		out[i].Selected = false
		for gi := range groups {
			if _, ok := hit[gi]; ok {
				continue
			}
			if gi < len(sources) {
				out[i].ShardMissing = append(out[i].ShardMissing, sources[gi])
			}
		}
	}
	return out
}

// mergeShardColumn 分表同名列合并：长度取最大，只有全部非空才非空，注释取第一个非空的，默认值不一致时不带。
func mergeShardColumn(dst *ColumnInfo, c ColumnInfo) {
	if c.IsPrimaryKey {
		dst.IsPrimaryKey = true
	}
	if c.CharMaxLen > dst.CharMaxLen {
		dst.CharMaxLen = c.CharMaxLen
	}
	if c.Precision > dst.Precision {
		dst.Precision = c.Precision
	}
	if c.Scale > dst.Scale {
		dst.Scale = c.Scale
	}
	if c.IsNullable == nil || *c.IsNullable {
		t := true
		dst.IsNullable = &t
	}
	if strings.TrimSpace(dst.Comment) == "" {
		dst.Comment = c.Comment
	}
	if strings.TrimSpace(dst.DefaultExpr) != strings.TrimSpace(c.DefaultExpr) {
		dst.DefaultExpr = ""
		dst.defaultConflict = true
	}
}

func ListSRColumns(ctx context.Context, db *sql.DB, schema, table string) ([]string, error) {
	schema, table = SplitSchemaTable(schema, table)
	if schema == "" {
		schema = "public"
	}
	rows, err := db.QueryContext(ctx, `SELECT column_name FROM information_schema.columns WHERE table_schema = ? AND table_name = ? ORDER BY ordinal_position`, schema, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err == nil && n != "" && !IsSRMetaColumn(n) {
			names = append(names, n)
		}
	}
	if names == nil {
		names = []string{}
	}
	return names, rows.Err()
}

func DiffPGMinusSR(pgCols []ColumnInfo, srNames []string) []SchemaDiffColumn {
	sr := map[string]struct{}{}
	for _, n := range srNames {
		sr[strings.ToLower(strings.TrimSpace(n))] = struct{}{}
	}
	var out []SchemaDiffColumn
	for _, c := range pgCols {
		name := strings.TrimSpace(c.Name)
		if name == "" || c.IsPrimaryKey {
			continue
		}
		if _, ok := sr[strings.ToLower(name)]; ok {
			continue
		}
		nullable := false
		if c.IsNullable != nil {
			nullable = *c.IsNullable
		}
		d := SchemaDiffColumn{
			Name:       name,
			PGType:     c.DataType,
			SRType:     MapPGColumnToSR(c),
			Selected:   true,
			Nullable:   nullable,
			PGTypeFull: pgTypeFull(c),
			NotNull:    c.IsNullable != nil && !nullable,
			Comment:    strings.TrimSpace(c.Comment),
		}
		if !c.IsIdentity && !pgDefaultLooksLikeIdentity(c.DefaultExpr) {
			d.PGDefault = strings.TrimSpace(c.DefaultExpr)
		}
		d.SRDefault, _, d.Note = alterColumnDefault(d, d.SRType)
		if c.defaultConflict {
			d.Note = strings.TrimSpace(d.Note + " 各分表默认值不一致，未带源端默认值。")
		}
		out = append(out, d)
	}
	if out == nil {
		out = []SchemaDiffColumn{}
	}
	return out
}

func BuildAlterAddColumnSQL(targetDB, targetTable string, cols []SchemaDiffColumn) string {
	if strings.TrimSpace(targetDB) == "" || strings.TrimSpace(targetTable) == "" || len(cols) == 0 {
		return ""
	}
	var adds []string
	for _, c := range cols {
		if strings.TrimSpace(c.Name) == "" {
			continue
		}
		typ := strings.TrimSpace(c.SRType)
		if typ == "" {
			typ = MapPGTypeToSR(c.PGType)
		}
		def, notNull, _ := alterColumnDefault(c, typ)
		parts := []string{fmt.Sprintf("ADD COLUMN `%s` %s", c.Name, typ)}
		if notNull {
			parts = append(parts, "NOT NULL")
		}
		if def != "" {
			parts = append(parts, "DEFAULT "+def)
		}
		if cmt := escapeSRComment(c.Comment); cmt != "" {
			parts = append(parts, "COMMENT '"+cmt+"'")
		}
		adds = append(adds, strings.Join(parts, " "))
	}
	if len(adds) == 0 {
		return ""
	}
	return fmt.Sprintf("ALTER TABLE `%s`.`%s` %s;", targetDB, targetTable, strings.Join(adds, ", "))
}

func pgTypeFull(c ColumnInfo) string {
	dt := strings.TrimSpace(c.DataType)
	switch strings.ToLower(dt) {
	case "varchar", "bpchar", "character varying", "character":
		if c.CharMaxLen > 0 {
			return fmt.Sprintf("%s(%d)", dt, c.CharMaxLen)
		}
	case "numeric", "decimal":
		if c.Precision > 0 {
			return fmt.Sprintf("%s(%d,%d)", dt, c.Precision, c.Scale)
		}
	}
	return dt
}

// alterColumnDefault 按源端定义和 SR 类型算出 ADD COLUMN 的默认值和是否非空。
// 非空列没有可用默认值时按类型补一个，StarRocks 加非空列需要回填存量行；类型不允许默认值时退回可空。
func alterColumnDefault(c SchemaDiffColumn, srType string) (def string, notNull bool, note string) {
	if !c.NotNull {
		if c.PGDefault == "" {
			return "", false, ""
		}
		return mapPGDefaultToSR(alterPGCol(c, true), srType), false, ""
	}
	if !srTypeAllowsColumnDefault(srType) {
		return "", false, srType + " 不支持默认值，已按可空添加。"
	}
	def = mapPGDefaultToSR(alterPGCol(c, false), srType)
	if def != "" {
		return def, true, ""
	}
	def = srFillDefault(srType)
	return def, true, "源端无默认值，已补 DEFAULT " + def + " 以回填存量行。"
}

func alterPGCol(c SchemaDiffColumn, nullable bool) pgCol {
	return pgCol{Name: c.Name, UDT: c.PGType, IsNullable: nullable, Comment: c.Comment, DefaultExpr: c.PGDefault}
}

func srFillDefault(srType string) string {
	u := strings.ToUpper(strings.TrimSpace(srType))
	switch {
	case strings.HasPrefix(u, "DATETIME"):
		return "current_timestamp"
	case strings.HasPrefix(u, "DATE"):
		return srQuotedDefaultLiteral("1970-01-01")
	case strings.HasPrefix(u, "BOOLEAN"):
		return srQuotedDefaultLiteral("false")
	case strings.HasPrefix(u, "TINYINT"), strings.HasPrefix(u, "SMALLINT"), strings.HasPrefix(u, "INT"),
		strings.HasPrefix(u, "BIGINT"), strings.HasPrefix(u, "LARGEINT"), strings.HasPrefix(u, "FLOAT"),
		strings.HasPrefix(u, "DOUBLE"), strings.HasPrefix(u, "DECIMAL"):
		return srQuotedDefaultLiteral("0")
	}
	return srQuotedDefaultLiteral("")
}

func IsSRMetaColumn(name string) bool {
	n := strings.ToLower(strings.TrimSpace(name))
	return n == "__op" || n == "__deleted" || n == "__db" || n == "__table" || n == "__ts_ms"
}
