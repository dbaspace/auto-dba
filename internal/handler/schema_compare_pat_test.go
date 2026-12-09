package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"auto-dba/internal/dbmig"
	"auto-dba/internal/store"
)

func TestPATCompareUsageDoesNotCreate(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	h := &MigrationHandler{}
	r.POST("/api/v1/query/schema-compare", h.PATSchemaCompareCreate)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/query/schema-compare", strings.NewReader(`{"left":"db_ods"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status %d body %s", w.Code, w.Body.String())
	}
	var body struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body.Message, dbmig.CompareUsage) {
		t.Fatalf("应返回比较用法: %s", body.Message)
	}
}

func TestPATCompareAuditOnCreate(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var audits []*store.QueryAudit
	var started int
	patCompareCatalogHook = func(*gin.Context) ([]dbmig.CompareCatalogDB, error) {
		return []dbmig.CompareCatalogDB{
			{ID: "l", DBName: "db_left", InstanceID: "i1", DBType: "mysql", EnvLabel: "测试", Qualifiers: []string{"测试"}, TenantID: "t1"},
			{ID: "r", DBName: "db_right", InstanceID: "i2", DBType: "mysql", EnvLabel: "生产", Qualifiers: []string{"生产"}},
		}, nil
	}
	patCompareCreateHook = func(task *store.SchemaCompareTask) error {
		if task.LeftDB != "db_left" || task.RightDB != "db_right" {
			t.Fatalf("task %+v", task)
		}
		return nil
	}
	patCompareStartHook = func(string) { started++ }
	patCompareAuditHook = func(it *store.QueryAudit) { audits = append(audits, it) }
	t.Cleanup(func() {
		patCompareCatalogHook = nil
		patCompareCreateHook = nil
		patCompareStartHook = nil
		patCompareAuditHook = nil
	})

	r := gin.New()
	h := &MigrationHandler{}
	r.POST("/api/v1/query/schema-compare", h.PATSchemaCompareCreate)
	body := `{"left":"测试/db_left","right":"生产/db_right","tables":["tbl_secret"]}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/query/schema-compare", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d body %s", w.Code, w.Body.String())
	}
	if started != 1 {
		t.Fatalf("started %d", started)
	}
	if len(audits) != 1 {
		t.Fatalf("audits %d", len(audits))
	}
	it := audits[0]
	if it.Kind != "schema_compare" || !it.Success || it.Message != "任务已创建" {
		t.Fatalf("%+v", it)
	}
	if it.Statement != "表结构比较 测试/db_left 与 生产/db_right" {
		t.Fatalf("statement %q", it.Statement)
	}
	if strings.Contains(it.Statement, "tbl_secret") || strings.Contains(strings.ToLower(it.Statement), "select") {
		t.Fatalf("statement has detail %q", it.Statement)
	}
	if it.InstanceID != "" || it.InstanceName != "" || it.Target != "" || it.RowCount != 0 || it.ElapsedMS != 0 {
		t.Fatalf("extra fields %+v", it)
	}

	audits = nil
	bad := httptest.NewRequest(http.MethodPost, "/api/v1/query/schema-compare", strings.NewReader(`{"left":"db_left"}`))
	bad.Header.Set("Content-Type", "application/json")
	bw := httptest.NewRecorder()
	r.ServeHTTP(bw, bad)
	if bw.Code != http.StatusBadRequest {
		t.Fatalf("status %d", bw.Code)
	}
	if len(audits) != 0 {
		t.Fatalf("未建任务不应写审计: %+v", audits)
	}
}
