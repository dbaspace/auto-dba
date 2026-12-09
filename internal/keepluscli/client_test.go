package keepluscli

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHTTPUsesPATAndClientType(t *testing.T) {
	var gotAuth, gotType, gotPath string
	var gotBody map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotType = r.Header.Get("X-Client-Type")
		gotPath = r.URL.Path
		if r.Body != nil {
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &gotBody)
		}
		switch {
		case r.URL.Path == "/api/v1/query/catalog":
			_, _ = w.Write([]byte(`{"data":{"databases":[{"id":"db1","db_name":"ods","instance_id":"i1"}],"instances":[{"id":"i1","name":"pg","db_type":"postgres"}]}}`))
		case r.URL.Path == "/api/v1/query":
			_, _ = w.Write([]byte(`{"data":{"columns":["id"],"rows":[[1]]}}`))
		case strings.HasSuffix(r.URL.Path, "/redis/execute"):
			_, _ = w.Write([]byte(`{"columns":["result"],"rows":[["ok"]]}`))
		case strings.Contains(r.URL.Path, "/kafka/topics/") && strings.HasSuffix(r.URL.Path, "/messages"):
			_, _ = w.Write([]byte(`{"data":[{"key":"k","value":"v","partition":0,"offset":3}]}`))
		case strings.HasSuffix(r.URL.Path, "/kafka/topics"):
			_, _ = w.Write([]byte(`{"data":[{"name":"orders","partition_count":2,"message_count":9}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c, err := NewHTTP(srv.URL, "adba_pat_test")
	if err != nil {
		t.Fatal(err)
	}
	cat, err := c.Catalog(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if gotAuth != "Bearer adba_pat_test" || gotType != "cli" || gotPath != "/api/v1/query/catalog" {
		t.Fatalf("auth=%s type=%s path=%s", gotAuth, gotType, gotPath)
	}
	if len(cat.Databases) != 1 || cat.Databases[0].DBName != "ods" {
		t.Fatalf("catalog %+v", cat)
	}

	res, err := c.Query(context.Background(), "db1", "select 1 limit 1")
	if err != nil {
		t.Fatal(err)
	}
	if gotBody["database_id"] != "db1" || gotBody["sql"] != "select 1 limit 1" {
		t.Fatalf("query body %+v", gotBody)
	}
	if len(res.Columns) != 1 || res.Columns[0] != "id" || len(res.Rows) != 1 || res.Rows[0][0] != "1" {
		t.Fatalf("query %+v", res)
	}

	if _, err := c.Redis(context.Background(), "r1", "0", "GET k"); err != nil {
		t.Fatal(err)
	}
	if gotBody["command"] != "GET k" || !strings.HasSuffix(gotPath, "/instances/r1/redis/execute") {
		t.Fatalf("redis path=%s body=%+v", gotPath, gotBody)
	}
	topics, err := c.KafkaTopics(context.Background(), "k1")
	if err != nil {
		t.Fatal(err)
	}
	if len(topics.Rows) != 1 || topics.Rows[0][0] != "orders" {
		t.Fatalf("topics %+v", topics.Rows)
	}
	msgs, err := c.KafkaMessages(context.Background(), "k1", "orders", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs.Rows) != 1 || msgs.Rows[0][3] != "v" {
		t.Fatalf("messages %+v", msgs.Rows)
	}
}

func TestHTTPPrintsPlatformMessage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"未开通本地 AI/CLI/MCP 访问授权"}`))
	}))
	defer srv.Close()
	c, err := NewHTTP(srv.URL, "adba_pat_test")
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Catalog(context.Background())
	if err == nil || err.Error() != "未开通本地 AI/CLI/MCP 访问授权" {
		t.Fatalf("err %v", err)
	}
}

func TestQueryPrintsDenyCodeAndMessage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"当前来源地址不在授权范围内：203.0.113.8","code":"client_access_source"}`))
	}))
	defer srv.Close()
	c, err := NewHTTP(srv.URL, "adba_pat_test")
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Catalog(context.Background())
	if err == nil || err.Error() != "当前来源地址不在授权范围内：203.0.113.8（client_access_source）" {
		t.Fatalf("err %v", err)
	}
}

func TestQueryPrintsSensitiveColumnReason(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"message":"触发敏感数据脱敏：mobile"}`))
	}))
	defer srv.Close()
	c, err := NewHTTP(srv.URL, "adba_pat_test")
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Query(context.Background(), "db1", "select * from t limit 100")
	if err == nil || err.Error() != "触发敏感数据脱敏：mobile" {
		t.Fatalf("err %v", err)
	}
}

func TestWorkspaceFileIgnoresToken(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "svc", "api")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	body := "database: demo\ninstance: cache\ntoken: adba_pat_secret\n"
	if err := os.WriteFile(filepath.Join(root, ".keeplus.yaml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	ws, err := FindWorkspace(sub)
	if err != nil {
		t.Fatal(err)
	}
	if ws.Database != "demo" || ws.Instance != "cache" {
		t.Fatalf("workspace %+v", ws)
	}
	home := t.TempDir()
	_, token, err := ResolveAuth(home, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if token != "" || strings.Contains(token, "secret") {
		t.Fatalf("token %q", token)
	}
}

func TestLoginWritesConfigOnlyAfterCatalog(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Client-Type") != "cli" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"data":{"databases":[{"id":"1","db_name":"ods"}],"instances":[]}}`))
	}))
	defer srv.Close()
	home := t.TempDir()
	ws := t.TempDir()
	var out strings.Builder
	err := Login(context.Background(), LoginOptions{
		Home: home, URL: srv.URL, Token: "adba_pat_ok", Workspace: ws, Out: &out,
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(ConfigPath(home))
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(ConfigPath(home))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", info.Mode().Perm())
	}
	if !strings.Contains(string(raw), "adba_pat_ok") || !strings.Contains(string(raw), srv.URL) {
		t.Fatalf("config %s", raw)
	}
	rule, err := os.ReadFile(filepath.Join(ws, ".cursor", "rules", "keeplus-query.mdc"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rule), "adba_pat_ok") || !strings.Contains(string(rule), "keeplus query") || !strings.Contains(string(rule), "已经写明列的子查询") {
		t.Fatalf("rule %s", rule)
	}
	agents, err := os.ReadFile(filepath.Join(ws, "AGENTS.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(agents), "<!-- keeplus-query -->") || strings.Contains(string(agents), "adba_pat_ok") {
		t.Fatalf("agents %s", agents)
	}

	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"当前来源地址不在授权范围内"}`))
	}))
	defer bad.Close()
	home2 := t.TempDir()
	ws2 := t.TempDir()
	err = Login(context.Background(), LoginOptions{
		Home: home2, URL: bad.URL, Token: "adba_pat_bad", Workspace: ws2, Out: io.Discard,
	})
	if err == nil || err.Error() != "当前来源地址不在授权范围内" {
		t.Fatalf("err %v", err)
	}
	if _, statErr := os.Stat(ConfigPath(home2)); !os.IsNotExist(statErr) {
		t.Fatal("failed login must not write config")
	}
	if _, statErr := os.Stat(filepath.Join(ws2, ".cursor", "rules", "keeplus-query.mdc")); !os.IsNotExist(statErr) {
		t.Fatal("failed login must not write rule")
	}
	if _, statErr := os.Stat(filepath.Join(ws2, "AGENTS.md")); !os.IsNotExist(statErr) {
		t.Fatal("failed login must not write AGENTS.md")
	}
}

func TestMergeAgentsSectionKeepsOtherText(t *testing.T) {
	existing := "# 项目\n\n保留这段。\n\n<!-- keeplus-query -->\n旧说明\n<!-- /keeplus-query -->\n\n后面也保留。\n"
	next := mergeAgentsSection(existing, "<!-- keeplus-query -->\n新说明\n<!-- /keeplus-query -->\n")
	if !strings.Contains(next, "保留这段。") || !strings.Contains(next, "后面也保留。") || !strings.Contains(next, "新说明") {
		t.Fatalf("merged %s", next)
	}
	if strings.Contains(next, "旧说明") {
		t.Fatalf("old section remains %s", next)
	}
}

func TestShellSwitchesMode(t *testing.T) {
	s := NewSession("demo", "")
	var out strings.Builder
	done, err := s.ExecuteLine(context.Background(), nil, `\mode redis`, &out)
	if err != nil || done {
		t.Fatalf("done %v err %v", done, err)
	}
	if s.Mode != "redis" {
		t.Fatalf("mode %s", s.Mode)
	}
	done, err = s.ExecuteLine(context.Background(), nil, `\q`, &out)
	if err != nil || !done {
		t.Fatalf("quit done %v err %v", done, err)
	}
}

func TestResolveDuplicateName(t *testing.T) {
	dbs := []Database{{ID: "a", DBName: "ods"}, {ID: "b", DBName: "ods"}}
	if _, err := ResolveDatabase(dbs, "ods"); err == nil || !strings.Contains(err.Error(), "不唯一") {
		t.Fatalf("err %v", err)
	}
	id, err := ResolveDatabase(dbs, "a")
	if err != nil || id != "a" {
		t.Fatalf("id %s err %v", id, err)
	}
}

func TestResolveDatabaseByBoundDomain(t *testing.T) {
	report := "dorisdb.report.bj.restosuite.cn"
	member := "dorisdb.member.bj.restosuite.cn"
	etl := "doris.etl.bj.restosuite.cn"
	dbs := []Database{
		{ID: "report-ods", DBName: "db_ods", Domains: []string{report}},
		{ID: "report-ai", DBName: "db_ods_ai", Domains: []string{report}},
		{ID: "member-ods", DBName: "db_ods", Domains: []string{member}},
		{ID: "etl-ods", DBName: "db_ods", Domains: []string{etl}},
		{ID: "only", DBName: "shop"},
	}
	id, err := ResolveDatabase(dbs, report+"/db_ods")
	if err != nil || id != "report-ods" {
		t.Fatalf("report ods %s err %v", id, err)
	}
	id, err = ResolveDatabase(dbs, report+"/db_ods_ai")
	if err != nil || id != "report-ai" {
		t.Fatalf("report ai %s err %v", id, err)
	}
	id, err = ResolveDatabase(dbs, member+"/DB_ODS")
	if err != nil || id != "member-ods" {
		t.Fatalf("member %s err %v", id, err)
	}
	if _, err = ResolveDatabase(dbs, report); err == nil || !strings.Contains(err.Error(), "db_ods") || !strings.Contains(err.Error(), "db_ods_ai") {
		t.Fatalf("domain only err %v", err)
	}
	if _, err = ResolveDatabase(dbs, "db_ods"); err == nil || !strings.Contains(err.Error(), "不唯一") {
		t.Fatalf("name only err %v", err)
	}
	id, err = ResolveDatabase(dbs, "shop")
	if err != nil || id != "only" {
		t.Fatalf("unique name %s err %v", id, err)
	}
	id, err = ResolveDatabase(dbs, "etl-ods")
	if err != nil || id != "etl-ods" {
		t.Fatalf("id %s err %v", id, err)
	}
	id, err = ResolveDatabase(dbs, etl)
	if err != nil || id != "etl-ods" {
		t.Fatalf("single domain %s err %v", id, err)
	}
	if _, err = ResolveDatabase(dbs, report+"/missing"); err == nil || !strings.Contains(err.Error(), "没有库") {
		t.Fatalf("missing err %v", err)
	}
}

func TestCompareUsageWhenSideMissing(t *testing.T) {
	var errBuf strings.Builder
	code := Main([]string{"compare", "--left", "测试/db_ods", "--tables", "order_"}, nil, io.Discard, &errBuf)
	if code != 2 || !strings.Contains(errBuf.String(), "keeplus compare --left") || !strings.Contains(errBuf.String(), "--tables") || !strings.Contains(errBuf.String(), "--left 是源") {
		t.Fatalf("code %d %s", code, errBuf.String())
	}
}

func TestComparePrintsSummaryUnlessSQL(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.Path)
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/query/schema-compare":
			_, _ = w.Write([]byte(`{"data":{"id":"t1","status":"pending"}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/query/schema-compare/t1":
			_, _ = w.Write([]byte(`{"data":{"status":"completed","fix_sql":"ALTER TABLE order_0 ADD COLUMN x int;","summary":{"text":"比较库：测试/db_ods 对 生产/db_ods\n分表 order_：测试/db_ods 16 张，生产/db_ods 64 张。张数不同，按同一前缀比较，多出的分表不算缺表。"}}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	var out, errBuf strings.Builder
	code := Main([]string{"compare", "--url", srv.URL, "--token", "adba_pat_test", "--left", "测试/db_ods", "--right", "生产/db_ods"}, nil, &out, &errBuf)
	if code != 0 {
		t.Fatalf("code %d %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "比较库：测试/db_ods 对 生产/db_ods") || !strings.Contains(out.String(), "16 张") || strings.Contains(out.String(), "ALTER TABLE") {
		t.Fatalf("默认摘要不应带修复 SQL: %s", out.String())
	}
	out.Reset()
	code = Main([]string{"compare", "--url", srv.URL, "--token", "adba_pat_test", "--left", "测试/db_ods", "--right", "生产/db_ods", "--sql"}, nil, &out, &errBuf)
	if code != 0 || !strings.Contains(out.String(), "ALTER TABLE order_0") {
		t.Fatalf("code %d out %s err %s", code, out.String(), errBuf.String())
	}
	for _, p := range paths {
		if strings.Contains(p, "/api/v1/query") && !strings.Contains(p, "schema-compare") {
			t.Fatalf("不应执行查询: %s", p)
		}
	}
}
