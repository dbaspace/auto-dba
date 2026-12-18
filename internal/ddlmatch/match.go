// Package ddlmatch separates statement hints from evidence strong enough to link.
package ddlmatch

import (
	"auto-dba/internal/sqlcheck"
	"regexp"
	"strings"
)

const Rule = "ddl-v1"

type Statement struct {
	SQL    string `json:"sql"`
	Table  string `json:"table,omitempty"`
	Object string `json:"object,omitempty"`
	Action string `json:"action,omitempty"`
}

const ident = "[a-z_][a-z0-9_]*"
const table = ident + "(?:\\." + ident + ")?"

var heads = []*regexp.Regexp{
	regexp.MustCompile("(?i)^(alter\\s+table|create\\s+table|drop\\s+table|rename\\s+table|comment\\s+on\\s+column)\\s+(?:if\\s+(?:not\\s+)?exists\\s+)?(" + table + ")\\b(.*)$"),
	regexp.MustCompile("(?i)^(create\\s+(?:unique\\s+)?index)\\s+(?:if\\s+not\\s+exists\\s+)?" + ident + "\\s+on\\s+(" + table + ")\\b(.*)$"),
}
var field = regexp.MustCompile("(?i)^(add|alter|drop|rename|modify|change)\\s+(column|constraint|index|key)\\s+(?:if\\s+(?:not\\s+)?exists\\s+)?(" + ident + ")\\b")
var safeAdd = regexp.MustCompile("(?i)^alter table " + ident + "\\." + ident + " add column " + ident + " (?:text|bigint|integer|int|boolean|varchar\\([0-9]+\\))(?: not null)?(?: default (?:[0-9]+|true|false|''))?$")

func Parse(sql string) []Statement {
	var out []Statement
	for _, raw := range sqlcheck.SplitSQL(sql) {
		s := Statement{SQL: strings.TrimSpace(raw)}
		line := strings.Join(strings.Fields(raw), " ")
		for _, re := range heads {
			m := re.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			s.Action = strings.ToUpper(m[1])
			s.Table = m[2]
			rest := strings.TrimSpace(m[3])
			if s.Action == "COMMENT ON COLUMN" {
				if strings.HasPrefix(rest, ".") {
					s.Object = strings.Fields(rest)[0][1:]
				} else if k := strings.IndexByte(s.Table, '.'); k >= 0 {
					s.Object = s.Table[k+1:]
					s.Table = s.Table[:k]
				}
			} else if f := field.FindStringSubmatch(rest); f != nil {
				s.Object = f[3]
				s.Action = strings.ToUpper(f[1] + " " + f[2])
			}
			break
		}
		out = append(out, s)
	}
	return out
}

// Only a deliberately small, fully qualified grammar can be promoted. Never
// use lossy parsing, stripped comments, lowercased literals or object hints as proof.
func Eligible(sql string) bool { return EligibleFor("postgres", sql) }
func EligibleFor(engine, sql string) bool {
	if engine != "mysql" && engine != "postgres" {
		return false
	}
	seen := map[string]bool{}
	for _, part := range strings.Split(strings.TrimSuffix(strings.TrimSpace(sql), ";"), ";") {
		plain := strings.Join(strings.Fields(part), " ")
		if engine == "mysql" {
			f := strings.Fields(plain)
			if len(f) < 7 || strings.Contains(f[2], ".") {
				return false
			}
			f[2] = "current." + f[2]
			plain = strings.Join(f, " ")
		}
		if !safeAdd.MatchString(plain) {
			return false
		}
		f := strings.Fields(plain)
		idx := 5
		k := strings.ToLower(f[2] + "." + f[idx])
		if seen[k] {
			return false
		}
		seen[k] = true
	}
	return len(seen) > 0
}
func Grade(a, b []Statement) string {
	grade := "D"
	for _, x := range a {
		for _, y := range b {
			if x.SQL == y.SQL && x.SQL != "" {
				return "B"
			}
			if x.Table == "" || !strings.EqualFold(x.Table, y.Table) {
				continue
			}
			if (x.Action == "DROP TABLE") != (y.Action == "DROP TABLE") {
				continue
			}
			if x.Object != "" && strings.EqualFold(x.Object, y.Object) {
				if strings.HasPrefix(x.Action, "DROP ") != strings.HasPrefix(y.Action, "DROP ") {
					continue
				}
				return "B"
			}
			if x.Object == "" || y.Object == "" {
				grade = "C"
			}
		}
	}
	return grade
}

// Coverage consumes each production statement at most once, in execution order.
func Coverage(test, prod []Statement) []int {
	var matched []int
	j := 0
	for i, t := range test {
		for k := j; k < len(prod); k++ {
			if t.SQL == prod[k].SQL {
				matched = append(matched, i+1)
				j = k + 1
				break
			}
		}
	}
	return matched
}
