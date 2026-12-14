package handler

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"auto-dba/internal/dbprobe"
	"auto-dba/internal/dqlexport"
	"auto-dba/internal/secret"
	"auto-dba/internal/sqlexec"
	"auto-dba/internal/store"
)

const dqlPreviewTimeout = 8 * time.Second

var (
	rePreviewLimitOffset = regexp.MustCompile(`(?i)\s+limit\s+\d+\s+offset\s+\d+\s*;?\s*$`)
	rePreviewLimitComma  = regexp.MustCompile(`(?i)\s+limit\s+\d+\s*,\s*\d+\s*;?\s*$`)
)

// PreviewDQL POST /tickets/:id/preview — 只执行工单 SQL 的 1 行，不改工单、不覆盖导出文件。
func (h *TicketHandler) PreviewDQL(c *gin.Context) {
	it, err := h.loadIssueForActor(c, c.Param("id"))
	if err != nil || it == nil {
		c.JSON(http.StatusNotFound, gin.H{"message": "工单不存在"})
		return
	}
	if it.IssueType != store.IssueTypeDQL {
		c.JSON(http.StatusBadRequest, gin.H{"message": "仅数据导出工单可预览"})
		return
	}
	if err := h.bindExecutableSQL(it); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	sql, err := dqlPreviewSQL(it.SQLContent)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	rec, inst, err := h.resolveDQLExportTarget(c, it)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	host, err := h.resolveTicketDialHost(inst, it.Domain)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	password, err := secret.Decrypt(h.Secret, inst.Password)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "实例密码解密失败"})
		return
	}
	localCodes, execs, routeErr := h.executionCatalog()
	if routeErr != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": routeErr.Error()})
		return
	}
	dec := sqlexec.Decide(inst.IDC, localCodes, execs)
	if dec.Mode == sqlexec.ModeMissing {
		c.JSON(http.StatusBadRequest, gin.H{
			"message": fmt.Sprintf("环境 %s 未绑定执行器，无法预览", strings.TrimSpace(inst.IDC)),
		})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), dqlPreviewTimeout)
	defer cancel()
	var cols []string
	var rows [][]string
	if dec.Mode == sqlexec.ModeRemote {
		if dec.Executor == nil {
			c.JSON(http.StatusBadRequest, gin.H{"message": "执行器配置无效"})
			return
		}
		cols, rows, err = h.previewDQLRemote(ctx, it, inst, rec, host, password, sql, dec.Executor)
	} else {
		cols, rows, err = h.previewDQLLocal(ctx, it, inst, rec, host, password, sql)
	}
	if c.Request.Context().Err() != nil {
		return
	}
	if err != nil {
		msg := err.Error()
		if errors.Is(err, context.DeadlineExceeded) {
			msg = "预览超时，请再试一次"
		}
		c.JSON(http.StatusBadRequest, gin.H{"message": msg})
		return
	}
	if cols == nil {
		cols = []string{}
	}
	if rows == nil {
		rows = [][]string{}
	}
	c.JSON(http.StatusOK, gin.H{"columns": cols, "rows": rows})
}

func dqlPreviewSQL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("工单没有可预览的 SQL")
	}
	ens := dbprobe.EnsureQueryLimit(raw, 1, 1)
	sql := stripPreviewOffset(ens.SQL)
	if sql == "" {
		return "", errors.New("工单没有可预览的 SQL")
	}
	return sql, nil
}

// stripPreviewOffset 预览只取第一行，不保留 OFFSET，避免为跳过大量行去扫表。
func stripPreviewOffset(sql string) string {
	sql = strings.TrimSpace(sql)
	if sql == "" {
		return ""
	}
	semi := strings.HasSuffix(sql, ";")
	if !rePreviewLimitOffset.MatchString(sql) && !rePreviewLimitComma.MatchString(sql) {
		return sql
	}
	body := sql
	body = rePreviewLimitOffset.ReplaceAllString(body, "")
	body = rePreviewLimitComma.ReplaceAllString(body, "")
	body = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(body), ";"))
	body += " limit 1"
	if semi {
		body += ";"
	}
	return body
}

func (h *TicketHandler) previewDQLLocal(ctx context.Context, it *store.Issue, inst *store.Instance, rec *store.Database, host, password, sql string) ([]string, [][]string, error) {
	dial := *inst
	dial.Host = host
	qctx, cancel := context.WithTimeout(ctx, dqlPreviewTimeout)
	defer cancel()
	qctx = dbprobe.WithReadOnlySession(qctx)
	qctx = dbprobe.WithStatementTimeout(qctx, dqlPreviewTimeout)
	res, err := dbprobe.ExecQuery(qctx, &dial, password, rec.DBName, sql, 1)
	if err != nil {
		return nil, nil, err
	}
	applyDQLExportMask(res, it.SQLContent, h.dqlEncryptColumns(it))
	return previewCells(res)
}

func (h *TicketHandler) previewDQLRemote(ctx context.Context, it *store.Issue, inst *store.Instance, rec *store.Database, host, password, sql string, exec *sqlexec.Executor) ([]string, [][]string, error) {
	if err := sqlexec.Probe(ctx, exec.BaseURL, exec.Username, exec.Password); err != nil {
		return nil, nil, fmt.Errorf("执行器不可达: %s", err.Error())
	}
	jobID, err := sqlexec.SubmitExport(ctx, exec.BaseURL, exec.Username, exec.Password, sqlexec.ExportRequest{
		Format: "csv", SQL: sql, Limit: 1, TicketNo: it.TicketNo + "-preview",
		MaskColumns: h.dqlEncryptColumns(it),
		Target: sqlexec.Target{
			InstanceID: inst.ID, InstanceName: inst.Name, Host: host, Port: inst.Port,
			Username: inst.Username, Password: password, DBName: rec.DBName, DBType: inst.DBType, Env: inst.IDC,
		},
	})
	if err != nil {
		return nil, nil, fmt.Errorf("下发预览失败: %s", err.Error())
	}
	stop := true
	defer func() {
		if !stop {
			return
		}
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = sqlexec.StopExport(stopCtx, exec.BaseURL, exec.Username, exec.Password, jobID)
		cancel()
	}()

	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	fails := 0
	for {
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-ticker.C:
		}
		view, err := sqlexec.GetExport(ctx, exec.BaseURL, exec.Username, exec.Password, jobID)
		if err != nil {
			if ctx.Err() != nil {
				return nil, nil, ctx.Err()
			}
			fails++
			if fails >= 8 {
				return nil, nil, fmt.Errorf("轮询执行器失败: %s", err.Error())
			}
			continue
		}
		fails = 0
		switch view.Status {
		case sqlexec.ExportFailed, sqlexec.ExportStopped:
			msg := strings.TrimSpace(view.Message)
			if msg == "" {
				msg = "预览失败"
			}
			return nil, nil, errors.New(msg)
		case sqlexec.ExportDone:
			cols, rows, ferr := fetchPreviewCSV(ctx, exec, jobID)
			if ferr == nil {
				stop = false
			}
			return cols, rows, ferr
		}
	}
}

func fetchPreviewCSV(ctx context.Context, exec *sqlexec.Executor, jobID string) ([]string, [][]string, error) {
	f, err := os.CreateTemp("", "dql-preview-*.csv.gz")
	if err != nil {
		return nil, nil, err
	}
	path := f.Name()
	_ = f.Close()
	defer os.Remove(path)
	if _, err := sqlexec.FetchExportFile(ctx, exec.BaseURL, exec.Username, exec.Password, jobID, path); err != nil {
		return nil, nil, fmt.Errorf("读取预览结果失败: %s", err.Error())
	}
	raw, err := gunzipLimited(path, 1<<20)
	if err != nil {
		return nil, nil, err
	}
	return parsePreviewCSV(raw)
}

func gunzipLimited(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return nil, fmt.Errorf("解析预览结果失败")
	}
	defer zr.Close()
	body, err := io.ReadAll(io.LimitReader(zr, limit+1))
	if err != nil {
		return nil, fmt.Errorf("解析预览结果失败")
	}
	if int64(len(body)) > limit {
		return nil, errors.New("预览结果过大")
	}
	return body, nil
}

func previewCells(res *dbprobe.QueryResult) ([]string, [][]string, error) {
	cols := []string{}
	rows := [][]string{}
	if res == nil {
		return cols, rows, nil
	}
	cols = append(cols, res.Columns...)
	if len(res.Rows) == 0 {
		return cols, rows, nil
	}
	src := res.Rows[0]
	row := make([]string, len(cols))
	for i := range cols {
		var v any
		if i < len(src) {
			v = src[i]
		}
		row[i] = dqlexport.CellString(v)
	}
	return cols, [][]string{row}, nil
}

func parsePreviewCSV(body []byte) ([]string, [][]string, error) {
	body = bytes.TrimPrefix(body, []byte{0xEF, 0xBB, 0xBF})
	r := csv.NewReader(bytes.NewReader(body))
	r.FieldsPerRecord = -1
	recs, err := r.ReadAll()
	if err != nil {
		return nil, nil, fmt.Errorf("解析预览结果失败")
	}
	if len(recs) == 0 {
		return []string{}, [][]string{}, nil
	}
	cols := append([]string{}, recs[0]...)
	if len(cols) > 0 {
		cols[0] = strings.TrimPrefix(cols[0], "\uFEFF")
	}
	if len(recs) < 2 {
		return cols, [][]string{}, nil
	}
	row := append([]string{}, recs[1]...)
	if len(row) < len(cols) {
		padded := make([]string, len(cols))
		copy(padded, row)
		row = padded
	} else if len(row) > len(cols) {
		row = row[:len(cols)]
	}
	return cols, [][]string{row}, nil
}
