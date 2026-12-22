package handler

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func TestBoardCacheRedactionAndInvalidation(t *testing.T) {
	var cache boardCache
	calls := 0
	build := func(context.Context) (*releaseBoard, error) {
		calls++
		return &releaseBoard{Data: []releaseRow{{TestTickets: []prodTicket{{}}, ProdTickets: []prodTicket{{}}, Databases: []releaseDB{{Tickets: []prodTicket{{}}}}, Reasons: make([]string, 0, 3)}}}, nil
	}
	key := boardAudience{Tenant: "t", UserID: "a", View: "all"}
	get := func(k boardAudience, rev string, force bool) *releaseRow {
		b, err := cache.get(context.Background(), k, rev, force, build)
		if err != nil {
			t.Fatal(err)
		}
		return &b.Data[0]
	}
	a := get(key, "1", false)
	a.TestTickets[0].Restricted = true
	a.ProdTickets[0].Restricted = true
	a.Databases[0].Tickets[0].Restricted = true
	a.Reasons = append(a.Reasons, "restricted")
	a.SQLSnippet = "visible"
	b := get(key, "1", false)
	if calls != 1 || b.TestTickets[0].Restricted || b.ProdTickets[0].Restricted || b.Databases[0].Tickets[0].Restricted || len(b.Reasons) != 0 || b.SQLSnippet != "" {
		t.Fatal("redaction or SQL leaked")
	}
	get(key, "2", false)
	get(key, "2", true)
	for _, k := range []boardAudience{{Tenant: "t", UserID: "b", View: "all"}, {Tenant: "t", UserID: "a", View: "mine"}, {Tenant: "z", UserID: "a", View: "all"}, {Tenant: "t", UserID: "a", View: "all", All: true}} {
		get(k, "2", false)
	}
	if calls != 7 {
		t.Fatal(calls)
	}
	e := cache.entries[key]
	e.expires = time.Now().Add(-time.Second)
	cache.entries[key] = e
	get(key, "2", false)
	if calls != 8 {
		t.Fatal("expired snapshot reused")
	}
}

func TestBoardCacheSharedBuild(t *testing.T) {
	var cache boardCache
	var calls atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	build := func(ctx context.Context) (*releaseBoard, error) {
		if calls.Add(1) == 1 {
			close(started)
		}
		<-release
		return &releaseBoard{}, ctx.Err()
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := cache.get(ctx, boardAudience{}, "v1", false, build); done <- err }()
	<-started
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	close(release)
	if _, err := cache.get(context.Background(), boardAudience{}, "v1", false, build); err != nil || calls.Load() != 1 {
		t.Fatalf("%v, builds=%d", err, calls.Load())
	}
}

func TestBoardCachedStatusPages(t *testing.T) {
	for _, count := range []int{644, 1006} {
		b := &releaseBoard{}
		for i := 0; i < count; i++ {
			status := "已上线"
			if i < 11 {
				status = "待核实"
			}
			b.Data = append(b.Data, releaseRow{Auto: status, TestTicketID: fmt.Sprint(i), TestTickets: []prodTicket{{TicketNo: fmt.Sprint(i)}}})
		}
		for _, status := range []string{"待核实", "已上线", ""} {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest("GET", "/?status="+status, nil)
			page := b.forViewer()
			page.paginate(c)
			want := map[string]int{"待核实": 11, "已上线": count - 11, "": count}[status]
			if page.Scanned != count || page.Total != want || len(page.Data) != min(20, want) || page.Counts["待核实"] != 11 {
				t.Fatal(page.Total, page.Scanned, page.Counts)
			}
		}
	}
}

func TestBoardPageRevalidation(t *testing.T) {
	page := &releaseBoard{Data: []releaseRow{{SQLSnippet: "visible"}}}
	send := func(tag, query string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("GET", "/"+query, nil)
		c.Request.Header.Set("If-None-Match", tag)
		sendReleasePage(c, page)
		c.Writer.WriteHeaderNow()
		return w
	}
	tag := send("", "").Header().Get("ETag")
	if tag == "" || send(tag, "").Code != 304 || send(tag, "?refresh=1").Code != 200 {
		t.Fatal("invalid revalidation")
	}
	page.Data[0].SQLSnippet = ""
	page.Data[0].Restricted = true
	if send(tag, "").Code != 200 {
		t.Fatal("reused a page with different permissions")
	}
}

func TestBoardCompletenessPages(t *testing.T) {
	b := &releaseBoard{}
	add := func(n int, status, completeness string) {
		for i := 0; i < n; i++ {
			b.Data = append(b.Data, releaseRow{
				Auto: status, Completeness: completeness, TestDB: "orders",
				TestTickets: []prodTicket{{TicketNo: fmt.Sprint(i)}},
			})
		}
	}
	add(24, "待提交生产单", "不完整")
	add(2, "执行失败", "不完整")
	add(3, "执行失败", "完整")
	add(4, "测试已完成", "完整")
	add(1, "待核实", "待核实")
	b.Data[len(b.Data)-1].TestDB = "another"
	filter := func(query string) *releaseBoard {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("GET", "/?db=orders&"+query, nil)
		page := b.forViewer()
		page.paginate(c)
		return page
	}
	p := filter("completeness=不完整&page=2")
	if p.Total != 26 || len(p.Data) != 6 || p.Scanned != 26 || p.Counts["执行失败"] != 2 ||
		p.CompletenessCounts["完整"] != 7 || p.CompletenessCounts["不完整"] != 26 || p.CompletenessCounts["待核实"] != 0 {
		t.Fatal(p.Total, p.Counts, p.CompletenessCounts)
	}
	p = filter("completeness=完整&status=执行失败")
	if p.Total != 3 || p.Scanned != 7 || p.Counts["测试已完成"] != 4 || p.CompletenessCounts["不完整"] != 2 || p.CompletenessCounts["完整"] != 3 {
		t.Fatal(p.Total, p.Counts, p.CompletenessCounts)
	}
	if p = filter(""); p.Total != 33 || p.Counts["待提交生产单"] != 24 || p.Counts["测试已完成"] != 4 {
		t.Fatal(p.Total, p.Counts, p.CompletenessCounts)
	}
}
