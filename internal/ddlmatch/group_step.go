package ddlmatch

import (
	"slices"
	"strings"
)

// Keep schema and table separate. A quoted identifier can itself contain dots.
type relation struct{ schema, table string }

func (r relation) String() string { return r.schema + r.table }

type groupStep struct {
	target     relation
	ord        int
	key        string
	index      int
	table      int
	tokens     []string
	adds, refs []string
}

func (v groupStep) action() string {
	switch {
	case v.index > 0:
		return "索引"
	case len(v.adds) > 0:
		return "加列"
	case len(v.refs) > 0:
		return "列注释"
	default:
		return "操作"
	}
}

func readStep(p Part) groupStep {
	t := strings.Split(p.Key, "\x00")
	i := locate(t)
	v := groupStep{ord: p.Ord, table: i, tokens: t}
	if i < 0 || !identifier(t[i]) {
		return v
	}
	v.target.table = t[i]
	start := i
	if i >= 2 && t[i-1] == "." && identifier(t[i-2]) {
		v.target.schema = t[i-2] + "."
		start -= 2
	}
	switch {
	case start == 2 && t[0] == "ALTER" && t[1] == "TABLE":
		v.adds = addedColumns(t[i+1:])
		if len(v.adds) == 0 {
			return v
		}
	case start == 3 && t[0] == "COMMENT" && t[1] == "ON" && t[2] == "COLUMN" && len(t) == i+5 && t[i+1] == "." && identifier(t[i+2]) && t[i+3] == "IS":
		v.refs = []string{t[i+2]}
	case t[0] == "CREATE" && start > 2 && t[start-1] == "ON":
		v.index = start - 2
		if !v.readIndex() {
			return v
		}
	default:
		return v
	}
	v.key = p.Key
	if v.index > 0 {
		v.key = strings.Join(t, "\x00")
	}
	return v
}

func skipExists(t []string) []string {
	if len(t) >= 3 && t[0] == "IF" && t[1] == "NOT" && t[2] == "EXISTS" {
		return t[3:]
	}
	return t
}

// Inspect each top-level operation but keep the whole statement as one key.
// Quoted strings, type dimensions and comments have already been tokenized.
func addedColumns(t []string) []string {
	var names []string
	for len(t) > 0 {
		if len(t) < 4 || t[0] != "ADD" || t[1] != "COLUMN" {
			return nil
		}
		t = skipExists(t[2:])
		if len(t) < 2 || !identifier(t[0]) || slices.Contains(names, t[0]) {
			return nil
		}
		names = append(names, t[0])
		depth, end := 0, len(t)
		for j, w := range t {
			if w == "," && depth == 0 {
				end = j
				break
			}
			switch w {
			case "(":
				depth++
			case ")":
				depth--
			case "REFERENCES", "CONSTRAINT", "PRIMARY", "UNIQUE":
				return nil
			}
			if depth < 0 {
				return nil
			}
		}
		if depth != 0 || end < 2 || end == len(t)-1 {
			return nil
		}
		if end == len(t) {
			break
		}
		t = t[end+1:]
	}
	return names
}

// Accept simple PostgreSQL index columns, never expression keys or INCLUDE.
// Case-fold only grammar positions inside the new comparison key.
func (v *groupStep) readIndex() bool {
	t := v.tokens
	head := t[1:v.index]
	if len(head) > 0 && head[0] == "UNIQUE" {
		head = head[1:]
	}
	if len(head) == 0 || head[0] != "INDEX" || !identifier(t[v.index]) {
		return false
	}
	head = head[1:]
	if len(head) > 0 && strings.EqualFold(head[0], "CONCURRENTLY") {
		head[0] = "CONCURRENTLY"
		head = head[1:]
	}
	if len(skipExists(head)) != 0 {
		return false
	}
	body := t[v.table+1:]
	if len(body) >= 2 && strings.EqualFold(body[0], "USING") && identifier(body[1]) {
		body[0] = "USING"
		body = body[2:]
	}
	if len(body) < 3 || body[0] != "(" {
		return false
	}
	for {
		if len(body) < 3 || !identifier(body[1]) {
			return false
		}
		v.refs = append(v.refs, body[1])
		body = body[2:]
		if strings.EqualFold(body[0], "ASC") || strings.EqualFold(body[0], "DESC") {
			body[0] = strings.ToUpper(body[0])
			body = body[1:]
		}
		if len(body) == 0 {
			return false
		}
		if body[0] == ")" {
			body = body[1:]
			break
		}
		if body[0] != "," {
			return false
		}
	}
	if len(body) == 0 {
		return true
	}
	if len(body) < 2 || !strings.EqualFold(body[0], "WHERE") {
		return false
	}
	body[0] = "WHERE"
	depth := 0
	for i, w := range body[1:] {
		switch {
		case w == "(":
			depth++
		case w == ")":
			depth--
		case strings.EqualFold(w, "AND"), strings.EqualFold(w, "OR"):
			body[i+1] = strings.ToUpper(w)
		case identifier(w):
			v.refs = append(v.refs, w)
		}
		if depth < 0 {
			return false
		}
	}
	return depth == 0
}

// Only remove a unique, whole _N segment. Require the same slot on every
// shard, even if removing different slots would yield the same name.
func (v groupStep) baseKey(base relation, n string) (string, int) {
	if v.key == "" {
		return "", -1
	}
	// Each step owns its token slice. Part.Key and the submitted SQL stay intact.
	t := v.tokens
	t[v.table] = base.table
	slot := 0
	if v.index > 0 {
		literal := t[v.index]
		parts := strings.Split(name(literal), "_")
		for i := 1; i < len(parts); i++ {
			if parts[i] == n {
				if slot != 0 {
					return "", -1
				}
				slot = i
			}
		}
		if slot > 0 {
			plain := strings.Join(slices.Delete(parts, slot, slot+1), "_")
			t[v.index] = strings.Replace(literal, name(literal), plain, 1)
		}
	}
	return strings.Join(t, "\x00"), slot
}
