package handler

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"auto-dba/internal/cdc"
	"auto-dba/internal/middleware"
	"auto-dba/internal/store"

	"github.com/gin-gonic/gin"
)

// AddTableTopicPreview 加表确认页：按父任务路由算出将预建的 topic、被路由改写跳过的 topic，以及会并入分表组的表。
func (h *CDCHandler) AddTableTopicPreview(c *gin.Context) {
	var raw map[string]any
	if err := c.ShouldBindJSON(&raw); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	ids := cdcParentIDsFromMap(raw)
	if len(ids) == 0 {
		if id := jsonAnyString(raw["parent_id"]); id != "" {
			ids = []string{id}
		}
	}
	if len(ids) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"message": "请至少选择一个 parent_id"})
		return
	}
	if len(ids) > cdcBatchAddTableMaxParents {
		ids = ids[:cdcBatchAddTableMaxParents]
	}
	base := hydrateCDCFromMap(raw)
	ctx, cancel := context.WithTimeout(c.Request.Context(), 30*time.Second)
	defer cancel()
	o := h.orch()
	items := make([]gin.H, 0, len(ids))
	for _, id := range ids {
		p := h.loadVisibleCDCInit(c, id)
		if p == nil || p.TaskType != "init" {
			items = append(items, gin.H{"parent_id": id, "message": "不是初始化任务"})
			continue
		}
		routers := h.parentTopicRouters(ctx, p)
		desc, merged := canonicalizeAddTableDescWith(p, base.Description, routers)
		item := addTableTopicPlan(ctx, o, p, desc, routers)
		item["parent_id"] = p.ID
		item["parent_name"] = p.Name
		item["merged"] = nonNilStrings(merged)
		items = append(items, item)
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "data": gin.H{"items": items}})
}

func addTableTopicPlan(ctx context.Context, o *cdc.Orchestrator, parent *store.CDCTask, childDesc string, routers []cdc.TopicRouter) gin.H {
	pe := cdc.ParseTaskExtra(parent.Description)
	ce := cdc.ParseTaskExtra(childDesc)
	prefix := firstNonEmpty(pe["topic_prefix"], ce["topic_prefix"])
	schema := firstNonEmpty(pe["source_schema"], ce["source_schema"], "public")
	maps := cdc.ParseMappingsJSON(ce["mappings"])
	if len(maps) == 0 {
		maps = cdc.ParseMappingsJSON(pe["mappings"])
	}
	rawTopics := cdc.CollectTaskKafkaTopics(prefix, schema, maps, extraCSVTables(childDesc))
	topics := cdc.ApplyTopicRouters(rawTopics, routers)
	var routed []gin.H
	keep := map[string]struct{}{}
	for _, t := range topics {
		keep[t] = struct{}{}
	}
	for _, t := range rawTopics {
		if _, ok := keep[t]; ok {
			continue
		}
		routed = append(routed, gin.H{"name": t, "routed_to": cdc.RouteTopic(t, routers)})
	}
	rows := make([]gin.H, 0, len(topics))
	brokers := ""
	if o != nil {
		merged := map[string]string{}
		for k, v := range pe {
			merged[k] = v
		}
		brokers = o.KafkaBrokers(merged)
	}
	var probeErr string
	exist := map[string]bool{}
	if brokers != "" && len(topics) > 0 {
		var err error
		exist, err = cdc.ProbeKafkaTopics(ctx, brokers, topics)
		if err != nil {
			probeErr = err.Error()
		}
	}
	for _, t := range topics {
		rows = append(rows, gin.H{"name": t, "exists": exist[t]})
	}
	if routed == nil {
		routed = []gin.H{}
	}
	return gin.H{"topics": rows, "routed": routed, "brokers": brokers, "probe_error": probeErr}
}

func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// staleTopicsContext 取根初始化任务的 Kafka 地址、topic 前缀和路由。
func (h *CDCHandler) staleTopicsContext(ctx context.Context, c *gin.Context) (*store.CDCTask, string, string, string, []cdc.TopicRouter, bool) {
	t, err := h.Store.GetCDCInTenant(c.Param("id"), effectiveListTenantID(h.Store, c))
	if err != nil || t == nil {
		c.JSON(http.StatusNotFound, gin.H{"message": "任务不存在"})
		return nil, "", "", "", nil, false
	}
	root := h.cdcRootTask(t)
	if root == nil {
		root = t
	}
	extra := cdc.ParseTaskExtra(root.Description)
	o := h.orch()
	brokers := o.KafkaBrokers(extra)
	if brokers == "" {
		c.JSON(http.StatusOK, gin.H{"ok": false, "message": "Kafka 未配置"})
		return nil, "", "", "", nil, false
	}
	routers := o.TaskTopicRouters(ctx, root, extra, cdc.ParseMappingsJSON(extra["mappings"]))
	return root, brokers, extra["topic_prefix"], firstNonEmpty(extra["source_schema"], "public"), routers, true
}

// StaleTopics 列出会被分表路由改写、没有消息的物理表 topic（只读）。
func (h *CDCHandler) StaleTopics(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 30*time.Second)
	defer cancel()
	_, brokers, prefix, schema, routers, ok := h.staleTopicsContext(ctx, c)
	if !ok {
		return
	}
	list, err := cdc.ListStaleShardTopics(ctx, brokers, prefix, schema, routers)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"ok": false, "message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "data": list})
}

// DeleteStaleTopics 删除勾选的多余 topic；只删重新核对后仍在多余列表里（路由改写且 0 条消息）的。
func (h *CDCHandler) DeleteStaleTopics(c *gin.Context) {
	var body struct {
		Topics []string `json:"topics"`
	}
	if err := c.ShouldBindJSON(&body); err != nil || len(body.Topics) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"message": "请选择要删除的 topic"})
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 40*time.Second)
	defer cancel()
	root, brokers, prefix, schema, routers, ok := h.staleTopicsContext(ctx, c)
	if !ok {
		return
	}
	list, err := cdc.ListStaleShardTopics(ctx, brokers, prefix, schema, routers)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"ok": false, "message": err.Error()})
		return
	}
	allowed := map[string]struct{}{}
	for _, s := range list {
		allowed[s.Name] = struct{}{}
	}
	var del, rejected []string
	for _, t := range body.Topics {
		t = strings.TrimSpace(t)
		if t == "" {
			continue
		}
		if _, ok := allowed[t]; ok {
			del = append(del, t)
		} else {
			rejected = append(rejected, t)
		}
	}
	if len(del) == 0 {
		c.JSON(http.StatusOK, gin.H{"ok": false, "message": "所选 topic 均不在多余列表中（可能已有消息或已删除）", "data": gin.H{"rejected": nonNilStrings(rejected)}})
		return
	}
	if err := cdc.DeleteKafkaTopics(ctx, brokers, del); err != nil {
		c.JSON(http.StatusOK, gin.H{"ok": false, "message": err.Error()})
		return
	}
	h.orch().AppendLog(root, "INFO", "kafka", fmt.Sprintf("%s 删除多余分表 topic %d 个: %s", middleware.Username(c), len(del), cdc.JoinSample(del, 50)))
	c.JSON(http.StatusOK, gin.H{"ok": true, "data": gin.H{"deleted": del, "rejected": nonNilStrings(rejected)}})
}
