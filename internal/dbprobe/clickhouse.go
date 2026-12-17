package dbprobe

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"auto-dba/internal/store"
	ch "github.com/ClickHouse/clickhouse-go/v2"
)

const ClickHouseProtocolTag = "clickhouse_protocol"

type clickHouseEndpoint struct {
	protocol string
	address  string
}

func protocolTag(tags []string) (string, error) {
	var protocol string
	for _, tag := range tags {
		key, value, ok := strings.Cut(tag, "=")
		if !strings.EqualFold(strings.TrimSpace(key), ClickHouseProtocolTag) {
			continue
		}
		if !ok || strings.TrimSpace(value) == "" || protocol != "" {
			return "", fmt.Errorf("ClickHouse 连接协议为空或重复")
		}
		protocol = strings.ToLower(strings.TrimSpace(value))
	}
	return protocol, nil
}

// PrepareClickHouseProtocol marks new instances explicitly. Missing tags on
// existing instances retain the original HTTP port mapping across edits.
func PrepareClickHouseProtocol(inst, old *store.Instance) error {
	mode, err := protocolTag(inst.Tags)
	if err != nil {
		return err
	}
	if mode == "" {
		if old != nil && normType(old.DBType) == "clickhouse" {
			mode, err = protocolTag(old.Tags)
			if err != nil {
				return err
			}
		} else {
			mode = "auto"
		}
		if mode != "" {
			inst.Tags = append(inst.Tags, ClickHouseProtocolTag+"="+mode)
		}
	}
	_, err = clickHouseTarget(inst, inst.Host)
	return err
}

func clickHouseTarget(inst *store.Instance, host string) (clickHouseEndpoint, error) {
	mode, err := protocolTag(inst.Tags)
	if err != nil {
		return clickHouseEndpoint{}, err
	}
	port := inst.Port
	if port < 1 || port > 65535 {
		return clickHouseEndpoint{}, fmt.Errorf("ClickHouse 端口无效")
	}
	switch mode {
	case "", "legacy":
		mode = "http"
		if port == 9000 || port == 9009 || port == 9440 {
			port = 8123
		}
	case "auto":
		switch port {
		case 9000:
			mode = "native"
		case 9440:
			mode = "native_tls"
		case 8123:
			mode = "http"
		case 8443:
			mode = "https"
		case 9009:
			return clickHouseEndpoint{}, fmt.Errorf("9009 通常用于节点间通信，请填写客户端端口或明确选择自定义协议")
		default:
			return clickHouseEndpoint{}, fmt.Errorf("非标准端口 %d，请明确选择 ClickHouse 连接协议", port)
		}
	case "native", "native_tls", "http", "https":
	default:
		return clickHouseEndpoint{}, fmt.Errorf("不支持的 ClickHouse 连接协议")
	}
	return clickHouseEndpoint{mode, net.JoinHostPort(strings.Trim(host, "[]"), strconv.Itoa(port))}, nil
}

func (ep clickHouseEndpoint) native() bool {
	return ep.protocol == "native" || ep.protocol == "native_tls"
}

func (ep clickHouseEndpoint) open(user, password, database string, timeout time.Duration) *sql.DB {
	opts := &ch.Options{
		Addr:        []string{ep.address},
		Auth:        ch.Auth{Database: database, Username: user, Password: password},
		DialTimeout: 5 * time.Second,
		ReadTimeout: timeout + 5*time.Second,
		Settings:    ch.Settings{"readonly": 1, "max_execution_time": max(1, int(timeout/time.Second))},
	}
	if ep.protocol == "native_tls" {
		host, _, _ := net.SplitHostPort(ep.address)
		opts.TLS = &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
	}
	return ch.OpenDB(opts)
}

func (ep clickHouseEndpoint) diagnose(err error) error {
	if err == nil {
		return nil
	}
	var ex *ch.Exception
	var ne net.Error
	var cert *tls.CertificateVerificationError
	var unknown x509.UnknownAuthorityError
	var record tls.RecordHeaderError
	msg := "连接失败，请检查地址、端口和协议"
	switch {
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, context.DeadlineExceeded) || errors.As(err, &ne) && ne.Timeout():
		msg = "连接或响应超时，请检查网络和服务端口"
	case errors.As(err, &cert) || errors.As(err, &unknown):
		msg = "TLS 证书校验失败，请检查证书和主机名"
	case errors.As(err, &record) || errors.Is(err, io.EOF) || strings.Contains(err.Error(), "unexpected packet") || strings.Contains(err.Error(), "malformed HTTP"):
		msg = "未收到有效响应，请检查协议和端口是否匹配"
	case errors.As(err, &ex):
		switch ex.Code {
		case 192, 193, 194, 516:
			msg = "认证失败，请检查账号、密码及访问来源"
		case 497:
			msg = "账号权限不足"
		case 159:
			msg = "查询超时"
		default:
			msg = fmt.Sprintf("服务端返回错误码 %d", ex.Code)
		}
	case errors.Is(err, errCHAuth):
		msg = "认证失败，请检查账号、密码及访问来源"
	case errors.Is(err, errCHAccess):
		msg = "账号权限不足"
	}
	return fmt.Errorf("ClickHouse %s %s %s", strings.ToUpper(ep.protocol), ep.address, msg)
}

var errCHAuth = errors.New("ClickHouse 认证失败")
var errCHAccess = errors.New("ClickHouse 权限不足")

// Keep HTTP and HTTPS on the selected endpoint even if a proxy redirects us.
func (ep clickHouseEndpoint) httpQuery(ctx context.Context, user, password, database, query string, timeout time.Duration) ([]byte, error) {
	u := url.URL{Scheme: ep.protocol, Host: ep.address}
	params := u.Query()
	if database != "" {
		params.Set("database", database)
	}
	if d, ok := statementTimeoutFrom(ctx); ok {
		params.Set("max_execution_time", strconv.Itoa(max(1, int(d/time.Second))))
	}
	method := http.MethodPost
	var body io.Reader = strings.NewReader(query)
	if database == "" && query == "SHOW DATABASES" {
		// Existing HTTP endpoints may restrict metadata discovery to GET.
		method = http.MethodGet
		params.Set("query", query)
		body = nil
	}
	u.RawQuery = params.Encode()
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-ClickHouse-User", user)
	if password != "" {
		req.Header.Set("X-ClickHouse-Key", password)
	}
	client := http.Client{Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxQueryPayloadBytes+1))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		code := resp.Header.Get("X-ClickHouse-Exception-Code")
		switch {
		case code == "497":
			return nil, errCHAccess
		case code == "516" || resp.StatusCode == 401:
			return nil, errCHAuth
		case resp.StatusCode == 403:
			return nil, errCHAccess
		case resp.StatusCode < 400:
			return nil, fmt.Errorf("ClickHouse 拒绝重定向，请核对协议和端口")
		}
		return nil, fmt.Errorf("ClickHouse HTTP %d %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	if len(data) > maxQueryPayloadBytes {
		return nil, fmt.Errorf("ClickHouse 返回结果超过 8 MB，请缩小查询范围")
	}
	return data, nil
}

func (ep clickHouseEndpoint) names(ctx context.Context, user, password, database, query string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	if ep.native() {
		db := ep.open(user, password, database, 8*time.Second)
		defer db.Close()
		rows, err := db.QueryContext(ctx, query)
		if err != nil {
			return nil, ep.diagnose(err)
		}
		defer rows.Close()
		names, err := scanNames(rows)
		return names, ep.diagnose(err)
	}
	data, err := ep.httpQuery(ctx, user, password, database, query, 8*time.Second)
	if err != nil {
		return nil, ep.diagnose(err)
	}
	var names []string
	for _, line := range strings.Split(string(data), "\n") {
		if name := strings.TrimSpace(line); name != "" {
			names = append(names, name)
		}
	}
	return names, nil
}

func CheckClickHouseConnection(ctx context.Context, inst *store.Instance, password string) error {
	host, user, _, err := instConn(inst)
	if err != nil {
		return err
	}
	ep, err := clickHouseTarget(inst, host)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	if ep.native() {
		db := ep.open(user, password, "", 8*time.Second)
		defer db.Close()
		var one int
		if err := db.QueryRowContext(ctx, "SELECT 1").Scan(&one); err != nil {
			return ep.diagnose(err)
		}
		if one == 1 {
			return nil
		}
	} else {
		data, err := ep.httpQuery(ctx, user, password, "", "SELECT 1", 8*time.Second)
		if err != nil {
			return ep.diagnose(err)
		}
		if strings.TrimSpace(string(data)) == "1" {
			return nil
		}
	}
	return ep.diagnose(io.EOF)
}

func queryClickHouse(ctx context.Context, inst *store.Instance, host, user, password, database, rawSQL string, limit int, timeout time.Duration) (*QueryResult, error) {
	ep, err := clickHouseTarget(inst, host)
	if err != nil {
		return nil, err
	}
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	sqlText := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(rawSQL), ";"))
	if ep.native() {
		db := ep.open(user, password, database, timeout)
		defer db.Close()
		result, err := scanQuery(ctx, db, sqlText, limit)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			var ex *ch.Exception
			if errors.As(err, &ex) {
				switch ex.Code {
				case 192, 193, 194, 516, 497, 159:
				default:
					return nil, err
				}
			}
			return nil, ep.diagnose(err)
		}
		return result, nil
	}
	if !strings.Contains(strings.ToUpper(sqlText), " FORMAT ") {
		sqlText += " FORMAT JSON"
	}
	body, err := ep.httpQuery(ctx, user, password, database, sqlText, timeout+5*time.Second)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var netErr net.Error
		if errors.As(err, &netErr) || errors.Is(err, io.EOF) || errors.Is(err, errCHAccess) || errors.Is(err, errCHAuth) {
			return nil, ep.diagnose(err)
		}
		return nil, err
	}
	return parseClickHouseBody(body, limit)
}
