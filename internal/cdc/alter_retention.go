package cdc

import (
	"context"
	"fmt"
	"strconv"
	"time"

	kafka "github.com/segmentio/kafka-go"
)

// StarRocks Progress is the last committed offset; Kafka's end is exclusive.
// Read only the retained range. Never write consumer group offsets.
func checkAlterRetention(ctx context.Context, p AlterRLPlan, progress string) error {
	offsets, err := progressValues(progress)
	if err != nil {
		return err
	}
	brokers := kafkaBrokerAddrs(p.brokers)
	if len(brokers) == 0 || len(p.job.Topics) == 0 {
		return fmt.Errorf("缺少 Kafka 地址或实际订阅，无法核验保留范围")
	}
	requests := map[string][]kafka.OffsetRequest{}
	for _, topic := range p.job.Topics {
		for key := range offsets {
			id, _ := strconv.Atoi(key)
			requests[topic] = append(requests[topic], kafka.FirstOffsetOf(id), kafka.LastOffsetOf(id))
		}
	}
	client := kafka.Client{Addr: kafka.TCP(brokers...), Timeout: 10 * time.Second}
	resp, err := client.ListOffsets(ctx, &kafka.ListOffsetsRequest{Topics: requests})
	if err != nil {
		return fmt.Errorf("读取 Kafka 保留范围失败: %w", err)
	}
	for topic := range requests {
		if err := verifyRetained(offsets, resp.Topics[topic]); err != nil {
			return fmt.Errorf("%s: %w", topic, err)
		}
	}
	return nil
}

func verifyRetained(offsets map[string]int64, parts []kafka.PartitionOffsets) error {
	seen := map[int]bool{}
	for _, part := range parts {
		n, ok := offsets[strconv.Itoa(part.Partition)]
		if part.Error != nil || !ok || part.FirstOffset < 0 || part.LastOffset < part.FirstOffset {
			return fmt.Errorf("无法核验分区 %d", part.Partition)
		}
		if n < part.FirstOffset-1 || n >= part.LastOffset {
			return fmt.Errorf("分区 %d 的已消费位点 %d 超出可续读范围，Kafka 当前范围 [%d,%d)，请核对并补偿", part.Partition, n, part.FirstOffset, part.LastOffset)
		}
		seen[part.Partition] = true
	}
	if len(seen) != len(offsets) {
		return fmt.Errorf("Kafka 返回分区不完整")
	}
	return nil
}
