package cdc

import (
	"context"
	"regexp"
	"sort"
	"strings"

	"auto-dba/internal/store"
)

const kafkaRegexRouterType = "org.apache.kafka.connect.transforms.RegexRouter"

// TopicRouter 是 Connect 上改写 topic 名的 SMT（ByLogicalTableRouter / RegexRouter），按 Java Matcher.matches 整串匹配。
type TopicRouter struct {
	Name        string
	Regex       string
	Replacement string
	re          *regexp.Regexp
	repl        string
}

var javaGroupRefRE = regexp.MustCompile(`\$(\d+)`)

func newTopicRouter(name, regex, replacement string) (TopicRouter, bool) {
	regex = strings.TrimSpace(regex)
	if regex == "" {
		return TopicRouter{}, false
	}
	re, err := regexp.Compile("^(?:" + regex + ")$")
	if err != nil {
		return TopicRouter{}, false
	}
	return TopicRouter{
		Name:        name,
		Regex:       regex,
		Replacement: replacement,
		re:          re,
		repl:        javaGroupRefRE.ReplaceAllString(replacement, "$${$1}"),
	}, true
}

// Apply 返回改写后的 topic；不匹配时原样返回。
func (r TopicRouter) Apply(topic string) (string, bool) {
	if r.re == nil || !r.re.MatchString(topic) {
		return topic, false
	}
	return r.re.ReplaceAllString(topic, r.repl), true
}

// TopicRoutersFromConfig 按 transforms 链顺序取出 topic 路由类 SMT。
func TopicRoutersFromConfig(cfg map[string]string) []TopicRouter {
	if cfg == nil {
		return nil
	}
	var out []TopicRouter
	for _, name := range splitTransformsChain(cfg["transforms"]) {
		typ := strings.TrimSpace(cfg["transforms."+name+".type"])
		var regex, repl string
		switch typ {
		case debeziumTransformByLogicalTableRouter:
			regex = cfg["transforms."+name+".topic.regex"]
			repl = cfg["transforms."+name+".topic.replacement"]
		case kafkaRegexRouterType:
			regex = cfg["transforms."+name+".regex"]
			repl = cfg["transforms."+name+".replacement"]
		default:
			continue
		}
		if r, ok := newTopicRouter(name, regex, repl); ok {
			out = append(out, r)
		}
	}
	return out
}

// ShardRoutersFromMappings 按分表组映射推出与 applyShardRouterTransforms 一致的路由，连接器配置读不到时兜底。
func ShardRoutersFromMappings(maps []TableMapping) []TopicRouter {
	_, shards := SplitMappings(ActiveMappings(maps), nil)
	var out []TopicRouter
	seen := map[string]struct{}{}
	for _, sg := range shards {
		name := sanitizeIdent(sg.LogicalName)
		regex := strings.TrimSpace(sg.Regex)
		if name == "" || regex == "" {
			continue
		}
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		if r, ok := newTopicRouter(name, "(.*)"+regex, "$1"+sg.LogicalName); ok {
			out = append(out, r)
		}
	}
	return out
}

// RouteTopic 依次套用路由，得到 Connect 实际写入的 topic。
func RouteTopic(topic string, routers []TopicRouter) string {
	for _, r := range routers {
		topic, _ = r.Apply(topic)
	}
	return topic
}

// ApplyTopicRouters 改写并去重排序。
func ApplyTopicRouters(topics []string, routers []TopicRouter) []string {
	seen := map[string]struct{}{}
	out := make([]string, 0, len(topics))
	for _, t := range topics {
		t = strings.TrimSpace(t)
		if t == "" {
			continue
		}
		t = RouteTopic(t, routers)
		if _, ok := seen[t]; ok {
			continue
		}
		seen[t] = struct{}{}
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}

// ResolveTaskKafkaTopics 先按映射算 topic，再按路由改写成 Connect 实际写入的 topic。
func ResolveTaskKafkaTopics(prefix, schema string, maps []TableMapping, tables []string, routers []TopicRouter) []string {
	return ApplyTopicRouters(CollectTaskKafkaTopics(prefix, schema, maps, tables), routers)
}

// ResolvePipelineTopicNames 状态探测用：CollectPipelineTopicNames 后再按路由改写。
func ResolvePipelineTopicNames(prefix, schema string, maps []TableMapping, tables []string, routers []TopicRouter) []string {
	return ApplyTopicRouters(CollectPipelineTopicNames(prefix, schema, maps, tables), routers)
}

// TaskTopicRouters 读取任务各连接器的路由；都读不到时按 fallbackMaps 推导。
func (o *Orchestrator) TaskTopicRouters(ctx context.Context, t *store.CDCTask, extra map[string]string, fallbackMaps []TableMapping) []TopicRouter {
	var out []TopicRouter
	loaded := false
	if o != nil && extra != nil {
		for _, name := range o.taskConnectorNames(t, extra) {
			cfg, err := o.ConnectorConfig(ctx, extra, name)
			if err != nil || cfg == nil {
				continue
			}
			loaded = true
			out = append(out, TopicRoutersFromConfig(cfg)...)
		}
	}
	if !loaded {
		out = ShardRoutersFromMappings(fallbackMaps)
	}
	return dedupeTopicRouters(out)
}

// CanonicalizeAddTableMappings 把会被现有分表路由改写到逻辑 topic 的单表映射并入分表组。
// 只处理形如 (.*)X -> $1logical 的路由：shard_pattern 取 X，Debezium 合并配置时生成的路由与原路由一致，不会覆盖成别的正则。
// 匹配不上的单表原样保留。merged 列出被并入的「源表 -> 逻辑表」。
func CanonicalizeAddTableMappings(addMaps []TableMapping, routers []TopicRouter, prefix, schema string) (out []TableMapping, merged []string) {
	if len(addMaps) == 0 || len(routers) == 0 {
		return addMaps, nil
	}
	base := BuildKafkaTopicName(prefix, schema, "x")
	base = strings.TrimSuffix(base, "x")
	type hit struct {
		logical string
		pattern string
	}
	resolve := func(src string) (hit, bool) {
		topic := base + src
		for _, r := range routers {
			routed, ok := r.Apply(topic)
			if !ok {
				continue
			}
			if !strings.HasPrefix(r.Regex, "(.*)") || !strings.HasPrefix(r.Replacement, "$1") {
				return hit{}, false
			}
			logical := strings.TrimPrefix(r.Replacement, "$1")
			if logical == "" || strings.EqualFold(logical, src) || routed != base+logical {
				return hit{}, false
			}
			return hit{logical: logical, pattern: strings.TrimPrefix(r.Regex, "(.*)")}, true
		}
		return hit{}, false
	}
	type conv struct {
		m   TableMapping
		src string
		h   hit
	}
	out = make([]TableMapping, 0, len(addMaps))
	groupIdx := map[string]int{}
	var convs []conv
	for _, m := range addMaps {
		src := cleanStringSlice(m.SourceTables)
		deleted := strings.EqualFold(strings.TrimSpace(m.Status), "deleted")
		if !deleted && !IsShardMapping(m) && len(src) == 1 {
			if h, ok := resolve(src[0]); ok {
				convs = append(convs, conv{m: m, src: src[0], h: h})
				continue
			}
		}
		if !deleted && IsShardMapping(m) {
			groupIdx[strings.ToLower(strings.TrimSpace(m.TargetTable))] = len(out)
		}
		out = append(out, m)
	}
	for _, c := range convs {
		merged = append(merged, c.src+" -> "+c.h.logical)
		key := strings.ToLower(c.h.logical)
		if idx, ok := groupIdx[key]; ok {
			if !containsFold(out[idx].SourceTables, c.src) {
				out[idx].SourceTables = append(out[idx].SourceTables, c.src)
			}
			continue
		}
		g := c.m
		g.SourceTables = []string{c.src}
		g.TargetTable = c.h.logical
		g.IsShardGroup = true
		g.ShardPattern = c.h.pattern
		g.KafkaTopics = nil
		groupIdx[key] = len(out)
		out = append(out, g)
	}
	return out, merged
}

// subtractFoldTopics 返回 all 中不在 keep 里的 topic（大小写不敏感）。
func subtractFoldTopics(all, keep []string) []string {
	set := map[string]struct{}{}
	for _, k := range keep {
		set[strings.ToLower(strings.TrimSpace(k))] = struct{}{}
	}
	var out []string
	for _, a := range all {
		if _, ok := set[strings.ToLower(strings.TrimSpace(a))]; ok {
			continue
		}
		out = append(out, a)
	}
	return out
}

func dedupeTopicRouters(in []TopicRouter) []TopicRouter {
	seen := map[string]struct{}{}
	out := make([]TopicRouter, 0, len(in))
	for _, r := range in {
		k := r.Regex + "\x00" + r.Replacement
		if _, ok := seen[k]; ok {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, r)
	}
	return out
}
