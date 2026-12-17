package handler

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"

	"auto-dba/internal/config"
	"github.com/gin-gonic/gin"
	"golang.org/x/sync/singleflight"
)

// A snapshot precedes grant checks, pagination and page SQL hydration.
// Only group selection depends on the viewer; never cache an authorized response here.
type boardAudience struct {
	Tenant, Scope, UserID, Username, View, Text string
	All                                         bool
}

type boardEntry struct {
	board    *releaseBoard
	revision string
	expires  time.Time
}

type boardCache struct {
	mu      sync.Mutex
	entries map[boardAudience]boardEntry
	flights singleflight.Group
}

func (cache *boardCache) lookup(key boardAudience, revision string) *releaseBoard {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	entry := cache.entries[key]
	if entry.revision == revision && time.Now().Before(entry.expires) {
		return entry.board
	}
	return nil
}

func (cache *boardCache) remember(key boardAudience, revision string, b *releaseBoard) {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if cache.entries == nil {
		cache.entries = make(map[boardAudience]boardEntry)
	}
	delete(cache.entries, key)
	var oldest boardAudience
	var earliest time.Time
	now := time.Now()
	for k, e := range cache.entries {
		if !now.Before(e.expires) {
			delete(cache.entries, k)
			continue
		}
		if earliest.IsZero() || e.expires.Before(earliest) {
			oldest, earliest = k, e.expires
		}
	}
	if len(cache.entries) >= 16 {
		delete(cache.entries, oldest)
	}
	cache.entries[key] = boardEntry{b, revision, now.Add(time.Minute)}
}

// Visibility redaction modifies ticket flags, reasons and nested database tickets.
// Copy these slices before any per-request changes. Other lookup data is read-only.
func (b *releaseBoard) forViewer() *releaseBoard {
	copyBoard := *b
	copyBoard.Data = slices.Clone(b.Data)
	for i := range copyBoard.Data {
		r := &copyBoard.Data[i]
		r.Reasons = slices.Clip(r.Reasons)
		r.TestTickets = slices.Clone(r.TestTickets)
		r.ProdTickets = slices.Clone(r.ProdTickets)
		r.Databases = slices.Clone(r.Databases)
		for j := range r.Databases {
			r.Databases[j].Tickets = slices.Clone(r.Databases[j].Tickets)
		}
	}
	return &copyBoard
}

func (cache *boardCache) get(ctx context.Context, key boardAudience, revision string, force bool, build func(context.Context) (*releaseBoard, error)) (*releaseBoard, error) {
	if !force {
		if hit := cache.lookup(key, revision); hit != nil {
			return hit.forViewer(), nil
		}
	}
	// A cancelled Tab request must not cancel the shared build for its successor.
	flightKey, _ := json.Marshal([]any{key, revision, force})
	result := cache.flights.DoChan(string(flightKey), func() (any, error) {
		if !force {
			if hit := cache.lookup(key, revision); hit != nil {
				return hit, nil
			}
		}
		work, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		b, err := build(work)
		if err != nil {
			return nil, err
		}
		cache.remember(key, revision, b)
		return b, nil
	})
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case res := <-result:
		if res.Err != nil {
			return nil, res.Err
		}
		return res.Val.(*releaseBoard).forViewer(), nil
	}
}

func (h *TicketHandler) listReleaseGroups(ctx context.Context, key boardAudience, force bool, keep func(boardGroup) bool) (*releaseBoard, error) {
	build := func(ctx context.Context) (*releaseBoard, error) {
		return h.queryReleaseBoard(ctx, key.Scope, "", "", key.Text, keep)
	}
	revision, err := h.Store.BoardRevision(ctx, key.Scope)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return build(ctx)
	}
	if live := config.Live(); live != nil {
		groups, _ := json.Marshal(live.Ticket.EnvGroups)
		revision += string(groups)
	}
	return h.releaseCache.get(ctx, key, revision, force, build)
}

// Only validate the browser's cached page after all visibility checks and
// redactions. The digest includes the final permitted SQL, targets and counts.
func sendReleasePage(c *gin.Context, b *releaseBoard) {
	payload, err := json.Marshal(b)
	if err != nil {
		c.JSON(500, gin.H{"message": "变更列表生成失败"})
		return
	}
	etag := fmt.Sprintf(`"%x"`, sha256.Sum256(payload))
	c.Header("Cache-Control", "private, no-store")
	c.Header("ETag", etag)
	if c.GetHeader("If-None-Match") == etag && c.Query("refresh") != "1" {
		c.Status(http.StatusNotModified)
		return
	}
	c.Data(http.StatusOK, "application/json; charset=utf-8", payload)
}
