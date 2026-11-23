package handler

import (
	"log"
	"sync"
	"time"

	"auto-dba/internal/store"
)

// cdcSlimCache 列表用瘦身 description 缓存：键为任务 id，按元库 md5 摘要判定是否失效。
type cdcSlimCache struct {
	mu      sync.RWMutex
	entries map[string]cdcSlimEntry
}

type cdcSlimEntry struct {
	digest string
	slim   string
}

const cdcSlimCacheMax = 20000

var cdcListSlimCache = &cdcSlimCache{entries: map[string]cdcSlimEntry{}}

func (c *cdcSlimCache) get(id, digest string) (string, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	e, ok := c.entries[id]
	if !ok || e.digest != digest {
		return "", false
	}
	return e.slim, true
}

func (c *cdcSlimCache) put(id, digest, slim string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.entries) >= cdcSlimCacheMax {
		c.entries = map[string]cdcSlimEntry{}
	}
	c.entries[id] = cdcSlimEntry{digest: digest, slim: slim}
}

// WarmListCache 启动时后台预热全部任务的瘦身 description，避免重启后首个列表请求全量拉正文。
func (h *CDCHandler) WarmListCache() {
	start := time.Now()
	list, err := h.listCDCSlim("", "", "")
	if err != nil {
		log.Printf("cdc list cache warm failed: %v", err)
		return
	}
	log.Printf("cdc list cache warmed tasks=%d in %s", len(list), time.Since(start).Round(time.Millisecond))
}

// listCDCSlim 列表专用：只拉 description 摘要，命中缓存的直接用瘦身结果，未命中的批量取正文后瘦身入缓存。
// 摘要查询失败时回退到全量查询，结果与原逻辑一致。
func (h *CDCHandler) listCDCSlim(tenantID, status, taskType string) ([]store.CDCTask, error) {
	list, digests, err := h.Store.ListCDCDigestInTenant(tenantID, status, taskType)
	if err != nil {
		list, err = h.Store.ListCDCInTenant(tenantID, status, taskType)
		if err != nil {
			return nil, err
		}
		for i := range list {
			list[i].Description = slimCDCDescriptionForList(list[i].Description)
		}
		return list, nil
	}
	var miss []string
	for i := range list {
		if slim, ok := cdcListSlimCache.get(list[i].ID, digests[list[i].ID]); ok {
			list[i].Description = slim
			continue
		}
		miss = append(miss, list[i].ID)
	}
	if len(miss) == 0 {
		return list, nil
	}
	descs, err := h.Store.CDCDescriptions(miss)
	if err != nil {
		return nil, err
	}
	need := make(map[string]bool, len(miss))
	for _, id := range miss {
		need[id] = true
	}
	for i := range list {
		id := list[i].ID
		if !need[id] {
			continue
		}
		slim := slimCDCDescriptionForList(descs[id])
		list[i].Description = slim
		cdcListSlimCache.put(id, digests[id], slim)
	}
	return list, nil
}
