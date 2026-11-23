package kafka

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	kafkago "github.com/segmentio/kafka-go"

	"auto-dba/internal/store"
)

// TopicSpec 是工单建 Topic 的参数；为 0 或空的项交给 broker 默认值。
type TopicSpec struct {
	Name          string
	Partitions    int
	Replication   int
	CleanupPolicy string
	RetentionMS   int64
}

func clientAt(inst *store.Instance, addr string) *kafkago.Client {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		addr = bootstrapAddr(inst)
	}
	return &kafkago.Client{Addr: kafkago.TCP(addr), Timeout: dialTimeout}
}

// TopicExists 判断 Topic 是否存在；addr 为空时用实例地址。
// 拉全量列表而不是按名查询：broker 开了 auto.create.topics.enable 时，按名查询会顺手建出 Topic。
func TopicExists(ctx context.Context, inst *store.Instance, addr, topic string) (bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	meta, err := clientAt(inst, addr).Metadata(ctx, &kafkago.MetadataRequest{})
	if err != nil {
		return false, fmt.Errorf("metadata: %w", err)
	}
	for _, t := range meta.Topics {
		if t.Name == topic && t.Error == nil {
			return true, nil
		}
	}
	return false, nil
}

// CreateTopic 按工单参数建 Topic；已存在时报错，不改动已有 Topic。
func CreateTopic(ctx context.Context, inst *store.Instance, addr string, spec TopicSpec) error {
	if ctx == nil {
		ctx = context.Background()
	}
	name := strings.TrimSpace(spec.Name)
	if name == "" {
		return errors.New("Topic 名称为空")
	}
	exists, err := TopicExists(ctx, inst, addr, name)
	if err != nil {
		return err
	}
	if exists {
		return fmt.Errorf("Topic %s 已存在", name)
	}
	cfg := kafkago.TopicConfig{
		Topic:             name,
		NumPartitions:     spec.Partitions,
		ReplicationFactor: spec.Replication,
	}
	if cfg.NumPartitions <= 0 {
		cfg.NumPartitions = -1
	}
	if cfg.ReplicationFactor <= 0 {
		cfg.ReplicationFactor = -1
	}
	if p := strings.TrimSpace(spec.CleanupPolicy); p != "" {
		cfg.ConfigEntries = append(cfg.ConfigEntries, kafkago.ConfigEntry{ConfigName: "cleanup.policy", ConfigValue: p})
	}
	if spec.RetentionMS > 0 {
		cfg.ConfigEntries = append(cfg.ConfigEntries, kafkago.ConfigEntry{ConfigName: "retention.ms", ConfigValue: strconv.FormatInt(spec.RetentionMS, 10)})
	}
	resp, err := clientAt(inst, addr).CreateTopics(ctx, &kafkago.CreateTopicsRequest{Topics: []kafkago.TopicConfig{cfg}})
	if err != nil {
		return err
	}
	if resp != nil && resp.Errors[name] != nil {
		return resp.Errors[name]
	}
	if inst != nil {
		InvalidateTopicListCache(inst.ID)
	}
	return nil
}

// DeleteTopicAt 用指定地址删 Topic；不存在时报错。
func DeleteTopicAt(ctx context.Context, inst *store.Instance, addr, topic string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	topic = strings.TrimSpace(topic)
	if topic == "" {
		return errors.New("Topic 名称为空")
	}
	exists, err := TopicExists(ctx, inst, addr, topic)
	if err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("Topic %s 不存在", topic)
	}
	resp, err := clientAt(inst, addr).DeleteTopics(ctx, &kafkago.DeleteTopicsRequest{Topics: []string{topic}})
	if err != nil {
		return err
	}
	if resp != nil && resp.Errors[topic] != nil {
		return resp.Errors[topic]
	}
	if inst != nil {
		InvalidateTopicListCache(inst.ID)
	}
	return nil
}
