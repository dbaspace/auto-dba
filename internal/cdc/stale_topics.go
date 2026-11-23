package cdc

import (
	"context"
	"fmt"
	"net"
	"sort"
	"strings"
	"time"

	kafkago "github.com/segmentio/kafka-go"
)

// StaleShardTopic 是会被分表路由改写、Connect 永远不会写入的物理表 topic。
type StaleShardTopic struct {
	Name       string `json:"name"`
	RoutedTo   string `json:"routed_to"`
	Partitions int    `json:"partitions"`
	Messages   int64  `json:"messages"`
}

func kafkaBrokerAddrs(brokers string) []string {
	var out []string
	for _, p := range strings.Split(brokers, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if _, _, err := net.SplitHostPort(p); err != nil {
			p = net.JoinHostPort(p, "9092")
		}
		out = append(out, p)
	}
	return out
}

// ListStaleShardTopics 列出 prefix.schema. 下会被路由改写且没有消息的 topic。只读全量元数据和 offset，不会建 topic。
func ListStaleShardTopics(ctx context.Context, brokers, prefix, schema string, routers []TopicRouter) ([]StaleShardTopic, error) {
	brokers = strings.TrimSpace(brokers)
	if brokers == "" {
		return nil, fmt.Errorf("kafka brokers empty")
	}
	if len(routers) == 0 {
		return []StaleShardTopic{}, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	base := strings.TrimSuffix(BuildKafkaTopicName(prefix, schema, "x"), "x")
	dialCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	conn, err := kafkago.DialContext(dialCtx, "tcp", firstKafkaAddr(brokers))
	if err != nil {
		return nil, fmt.Errorf("kafka dial: %w", err)
	}
	parts, err := conn.ReadPartitions()
	conn.Close()
	if err != nil {
		return nil, err
	}
	byTopic := map[string][]int{}
	for _, p := range parts {
		if !strings.HasPrefix(p.Topic, base) {
			continue
		}
		byTopic[p.Topic] = append(byTopic[p.Topic], p.ID)
	}
	cands := map[string]*StaleShardTopic{}
	reqs := map[string][]kafkago.OffsetRequest{}
	for topic, ids := range byTopic {
		routed := RouteTopic(topic, routers)
		if routed == topic {
			continue
		}
		cands[topic] = &StaleShardTopic{Name: topic, RoutedTo: routed, Partitions: len(ids)}
		for _, id := range ids {
			reqs[topic] = append(reqs[topic], kafkago.FirstOffsetOf(id), kafkago.LastOffsetOf(id))
		}
	}
	if len(cands) == 0 {
		return []StaleShardTopic{}, nil
	}
	cli := &kafkago.Client{Addr: kafkago.TCP(kafkaBrokerAddrs(brokers)...), Timeout: 15 * time.Second}
	resp, err := cli.ListOffsets(ctx, &kafkago.ListOffsetsRequest{Topics: reqs})
	if err != nil {
		return nil, fmt.Errorf("list offsets: %w", err)
	}
	for topic, offs := range resp.Topics {
		c := cands[topic]
		if c == nil {
			continue
		}
		first := map[int]int64{}
		last := map[int]int64{}
		for _, o := range offs {
			if o.Error != nil {
				return nil, fmt.Errorf("list offsets %s: %w", topic, o.Error)
			}
			if o.FirstOffset >= 0 {
				first[o.Partition] = o.FirstOffset
			}
			if o.LastOffset >= 0 {
				last[o.Partition] = o.LastOffset
			}
		}
		for p, l := range last {
			if n := l - first[p]; n > 0 {
				c.Messages += n
			}
		}
	}
	out := make([]StaleShardTopic, 0, len(cands))
	for _, c := range cands {
		if c.Messages == 0 {
			out = append(out, *c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// DeleteKafkaTopics 经 controller 删除 topic。
func DeleteKafkaTopics(ctx context.Context, brokers string, topics []string) error {
	topics = cleanStringSlice(topics)
	if len(topics) == 0 {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	unlock := lockKafkaBrokers(brokers)
	defer unlock()
	dialCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	conn, err := kafkago.DialContext(dialCtx, "tcp", firstKafkaAddr(brokers))
	if err != nil {
		return fmt.Errorf("kafka dial: %w", err)
	}
	defer conn.Close()
	controller, err := conn.Controller()
	if err != nil {
		return fmt.Errorf("kafka controller: %w", err)
	}
	ctrlConn, err := kafkago.DialContext(dialCtx, "tcp", net.JoinHostPort(controller.Host, fmt.Sprintf("%d", controller.Port)))
	if err != nil {
		return fmt.Errorf("kafka controller dial: %w", err)
	}
	defer ctrlConn.Close()
	return ctrlConn.DeleteTopics(topics...)
}
