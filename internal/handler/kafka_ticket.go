package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"auto-dba/internal/kafka"
	"auto-dba/internal/store"
	"auto-dba/internal/ticketexec"
)

const (
	kafkaActionCreateTopic = "create_topic"
	kafkaActionDeleteTopic = "delete_topic"
)

// kafkaTicketParams 存在 Kafka 工单 Issue.NeedRollback 里的执行参数。
type kafkaTicketParams struct {
	Action        string `json:"action"`
	Topic         string `json:"topic"`
	Partitions    int    `json:"partition,omitempty"`
	Replication   int    `json:"replication,omitempty"`
	CleanupPolicy string `json:"cleanup_policy,omitempty"`
	RetentionMS   int64  `json:"retention_ms,omitempty"`
	ScheduledAt   string `json:"scheduled_at,omitempty"`
}

func (p kafkaTicketParams) JSON() string {
	b, _ := json.Marshal(p)
	return string(b)
}

// parseKafkaTicketParams 先读 NeedRollback 的 JSON；早期工单没有 JSON，
// 回退到 tbl_kafka_orders 的 action/topic、SQLContent「action cluster/topic」和 description 尾行「partition= rf= cleanup= retention= scheduled=」。
func parseKafkaTicketParams(it *store.Issue, order *store.KafkaOrder) kafkaTicketParams {
	var p kafkaTicketParams
	if it == nil {
		return p
	}
	if raw := strings.TrimSpace(it.NeedRollback); strings.HasPrefix(raw, "{") {
		_ = json.Unmarshal([]byte(raw), &p)
	}
	if order != nil {
		if p.Action == "" {
			p.Action = strings.TrimSpace(order.Action)
		}
		if p.Topic == "" {
			p.Topic = strings.TrimSpace(order.Topic)
		}
	}
	if p.Action == "" || p.Topic == "" {
		action, topic := splitKafkaSQLContent(it.SQLContent)
		if p.Action == "" {
			p.Action = action
		}
		if p.Topic == "" {
			p.Topic = topic
		}
	}
	desc := it.Description
	if order != nil && strings.TrimSpace(order.Description) != "" {
		desc = order.Description
	}
	kv := descriptionKV(desc)
	if p.Partitions <= 0 {
		p.Partitions, _ = strconv.Atoi(kv["partition"])
	}
	if p.Replication <= 0 {
		p.Replication, _ = strconv.Atoi(kv["rf"])
	}
	if p.CleanupPolicy == "" {
		p.CleanupPolicy = kv["cleanup"]
	}
	if p.RetentionMS <= 0 {
		p.RetentionMS, _ = strconv.ParseInt(kv["retention"], 10, 64)
	}
	if p.ScheduledAt == "" {
		p.ScheduledAt = kv["scheduled"]
	}
	p.Action = strings.ToLower(strings.TrimSpace(p.Action))
	p.Topic = strings.TrimSpace(p.Topic)
	return p
}

func splitKafkaSQLContent(sqlContent string) (action, topic string) {
	parts := strings.Fields(strings.TrimSpace(sqlContent))
	if len(parts) == 0 {
		return "", ""
	}
	action = parts[0]
	if len(parts) < 2 {
		return action, ""
	}
	target := parts[1]
	if i := strings.LastIndex(target, "/"); i >= 0 {
		target = target[i+1:]
	}
	return action, target
}

// descriptionKV 解析 description 最后一行的 key=value 片段；scheduled 的值含空格，取到行尾。
func descriptionKV(desc string) map[string]string {
	out := map[string]string{}
	lines := strings.Split(strings.TrimSpace(desc), "\n")
	if len(lines) < 2 {
		return out
	}
	last := strings.TrimSpace(lines[len(lines)-1])
	if i := strings.Index(last, "scheduled="); i >= 0 {
		out["scheduled"] = strings.TrimSpace(last[i+len("scheduled="):])
		last = last[:i]
	}
	for _, f := range strings.Fields(last) {
		k, v, ok := strings.Cut(f, "=")
		if ok {
			out[k] = v
		}
	}
	return out
}

func validateKafkaTicketParams(p kafkaTicketParams) error {
	if p.Topic == "" {
		return errors.New("工单缺少 Topic")
	}
	switch p.Action {
	case kafkaActionCreateTopic, kafkaActionDeleteTopic:
		return nil
	default:
		return fmt.Errorf("不支持的 Kafka 工单类型: %s", p.Action)
	}
}

func kafkaDialAddr(host string, port int) string {
	host = strings.TrimSpace(host)
	if _, _, err := net.SplitHostPort(host); err == nil {
		return host
	}
	if port <= 0 {
		port = 9092
	}
	return net.JoinHostPort(host, strconv.Itoa(port))
}

func kafkaTicketSummary(p kafkaTicketParams) string {
	if p.Action == kafkaActionDeleteTopic {
		return fmt.Sprintf("delete_topic %s", p.Topic)
	}
	var b strings.Builder
	b.WriteString("create_topic " + p.Topic)
	if p.Partitions > 0 {
		fmt.Fprintf(&b, " partition=%d", p.Partitions)
	}
	if p.Replication > 0 {
		fmt.Fprintf(&b, " rf=%d", p.Replication)
	}
	if p.CleanupPolicy != "" {
		b.WriteString(" cleanup=" + p.CleanupPolicy)
	}
	if p.RetentionMS > 0 {
		fmt.Fprintf(&b, " retention=%d", p.RetentionMS)
	}
	return b.String()
}

func (h *TicketHandler) executeKafkaTicket(ctx context.Context, it *store.Issue) error {
	order, _ := h.Store.GetKafka(it.ID)
	p := parseKafkaTicketParams(it, order)
	started := time.Now().UTC().Format(time.RFC3339)
	res := &ticketexec.Result{StartedAt: started, Engine: "kafka"}
	finish := func(res *ticketexec.Result) error {
		if res.EndedAt == "" {
			res.EndedAt = time.Now().UTC().Format(time.RFC3339)
		}
		err := h.persistExec(it, res)
		if order != nil && !h.issueStopped(it.ID) {
			_ = h.Store.UpdateKafkaStatus(order.ID, it.Status)
		}
		return err
	}
	if err := validateKafkaTicketParams(p); err != nil {
		res.Message = err.Error()
		return finish(res)
	}
	inst, err := h.instanceUsableOrRegistered(it.InstanceID, it.TenantID)
	if err != nil {
		return err
	}
	if inst == nil {
		res.Message = "工单实例不存在"
		return finish(res)
	}
	if !strings.EqualFold(strings.TrimSpace(inst.DBType), "kafka") {
		res.Message = "实例类型不是 kafka"
		return finish(res)
	}
	host, err := h.resolveTicketDialHost(inst, it.Domain)
	if err != nil {
		res.Message = err.Error()
		return finish(res)
	}
	addr := kafkaDialAddr(host, inst.Port)
	h.saveProgress(it.ID, &store.ExecProgress{
		CurrentInstance: inst.Name,
		InstanceID:      inst.ID,
		Host:            addr,
		DBType:          inst.DBType,
		Engine:          "kafka",
		StmtIndex:       1,
		StmtTotal:       1,
	})
	cmd := kafkaTicketSummary(p)
	switch p.Action {
	case kafkaActionCreateTopic:
		err = kafka.CreateTopic(ctx, inst, addr, kafka.TopicSpec{
			Name:          p.Topic,
			Partitions:    p.Partitions,
			Replication:   p.Replication,
			CleanupPolicy: p.CleanupPolicy,
			RetentionMS:   p.RetentionMS,
		})
	case kafkaActionDeleteTopic:
		err = kafka.DeleteTopicAt(ctx, inst, addr, p.Topic)
	}
	ended := time.Now().UTC().Format(time.RFC3339)
	rec := ticketexec.Record{
		InstanceID: inst.ID, InstanceName: inst.Name, Host: addr, Port: inst.Port,
		SQL: cmd, StartedAt: started, EndedAt: ended, Order: 1,
	}
	res.StatementCount = 1
	res.EndedAt = ended
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) || h.issueStopped(it.ID) {
			return errExecStopped
		}
		rec.Status = "failed"
		rec.ErrorMessage = err.Error()
		res.Records = []ticketexec.Record{rec}
		res.FailCount = 1
		res.Message = err.Error()
		return finish(res)
	}
	rec.Status = "success"
	res.Records = []ticketexec.Record{rec}
	res.SuccessCount = 1
	res.SuccessSQLs = []ticketexec.SuccSQL{{Host: addr, SQL: cmd, Order: 1}}
	res.Success = true
	if p.Action == kafkaActionCreateTopic {
		res.Summary = fmt.Sprintf("已创建 Topic %s", p.Topic)
	} else {
		res.Summary = fmt.Sprintf("已删除 Topic %s", p.Topic)
	}
	return finish(res)
}
