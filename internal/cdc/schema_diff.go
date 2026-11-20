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
	case (dt == "varchar" || dt == "bpchar" || strings.Contains(dt, "char")) && c.CharMaxLen > 0 && c.CharMaxLen <= 65533:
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
			} else if c.IsPrimaryKey {
				union[seen[k]].IsPrimaryKey = true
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
		out = append(out, SchemaDiffColumn{
			Name:     name,
			PGType:   c.DataType,
			SRType:   MapPGColumnToSR(c),
			Selected: true,
			Nullable: nullable,
		})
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
		adds = append(adds, fmt.Sprintf("ADD COLUMN `%s` %s", c.Name, typ))
	}
	if len(adds) == 0 {
		return ""
	}
	return fmt.Sprintf("ALTER TABLE `%s`.`%s` %s;", targetDB, targetTable, strings.Join(adds, ", "))
}

func IsSRMetaColumn(name string) bool {
	n := strings.ToLower(strings.TrimSpace(name))
	return n == "__op" || n == "__deleted" || n == "__db" || n == "__table" || n == "__ts_ms"
}
