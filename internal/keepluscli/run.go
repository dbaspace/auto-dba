package keepluscli

import (
	"context"
	"flag"
	"fmt"
	"io"
	neturl "net/url"
	"os"
	"strings"
	"time"
)

// Main 执行 keeplus。args 不含程序名。
func Main(args []string, in io.Reader, out, errOut io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(errOut, usageText)
		return 2
	}
	switch args[0] {
	case "help", "-h", "--help":
		fmt.Fprint(out, usageText)
		return 0
	case "auth":
		return cmdAuth(args[1:], in, out, errOut)
	case "catalog":
		return cmdCatalog(args[1:], out, errOut)
	case "tables":
		return cmdTables(args[1:], out, errOut)
	case "query":
		return cmdQuery(args[1:], out, errOut)
	case "compare":
		return cmdCompare(args[1:], out, errOut)
	case "instances":
		return cmdInstances(args[1:], out, errOut)
	case "redis":
		return cmdRedis(args[1:], out, errOut)
	case "kafka":
		return cmdKafka(args[1:], out, errOut)
	case "shell":
		return cmdShell(args[1:], in, out, errOut)
	default:
		fmt.Fprintf(errOut, "未知命令 %s\n%s", args[0], usageText)
		return 2
	}
}

func cmdAuth(args []string, in io.Reader, out, errOut io.Writer) int {
	if len(args) == 0 || args[0] != "login" {
		fmt.Fprintln(errOut, "用法：keeplus auth login --url <平台地址>")
		return 2
	}
	fs := flag.NewFlagSet("login", flag.ContinueOnError)
	fs.SetOutput(errOut)
	url := fs.String("url", "", "平台地址")
	token := fs.String("token", "", "个人访问令牌")
	workspace := fs.String("workspace", "", "写入 AI 规则的工作区目录")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	home, err := homeDir()
	if err != nil {
		fmt.Fprintln(errOut, err.Error())
		return 1
	}
	ws := strings.TrimSpace(*workspace)
	if ws == "" {
		ws, err = os.Getwd()
		if err != nil {
			fmt.Fprintln(errOut, err.Error())
			return 1
		}
	}
	err = Login(context.Background(), LoginOptions{
		Home: home, URL: *url, Token: *token, Workspace: ws, In: in, Out: out,
	})
	if err != nil {
		fmt.Fprintln(errOut, err.Error())
		return 1
	}
	return 0
}

func cmdCompare(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("compare", flag.ContinueOnError)
	fs.SetOutput(errOut)
	left := fs.String("left", "", "源端，环境或域名/库名")
	right := fs.String("right", "", "目标端，环境或域名/库名")
	tables := fs.String("tables", "", "表名或前缀，逗号分隔")
	schema := fs.String("schema", "", "PostgreSQL schema，默认 public")
	withSQL := fs.Bool("sql", false, "输出修复 SQL，不执行")
	url, token := authFlags(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	wantTables := strings.TrimSpace(*tables) != ""
	if strings.TrimSpace(*left) == "" || strings.TrimSpace(*right) == "" {
		fmt.Fprintln(errOut, compareUsageText(wantTables))
		return 2
	}
	client, code := openClient(*url, *token, errOut)
	if code != 0 {
		return code
	}
	body := map[string]any{"left": strings.TrimSpace(*left), "right": strings.TrimSpace(*right)}
	if wantTables {
		body["tables"] = splitCSV(*tables)
	}
	if strings.TrimSpace(*schema) != "" {
		body["schema"] = strings.TrimSpace(*schema)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	text, err := client.Compare(ctx, body, *withSQL)
	if err != nil {
		fmt.Fprintln(errOut, err.Error())
		return 1
	}
	fmt.Fprintln(out, text)
	return 0
}

func compareUsageText(withTables bool) string {
	msg := "用法：keeplus compare --left <环境或域名>/<库名> --right <环境或域名>/<库名>"
	if withTables {
		msg += " --tables <表名或前缀>"
	}
	return msg + "\n--left 是源，--right 是目标。修复 SQL 只描述让目标对齐源。"
}

func splitCSV(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

func cmdCatalog(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("catalog", flag.ContinueOnError)
	fs.SetOutput(errOut)
	jsonOut := fs.Bool("json", false, "输出接口原文")
	url, token := authFlags(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	client, code := openClient(*url, *token, errOut)
	if code != 0 {
		return code
	}
	cat, err := client.Catalog(context.Background())
	if err != nil {
		fmt.Fprintln(errOut, err.Error())
		return 1
	}
	rows := make([][]string, 0, len(cat.Databases))
	for _, db := range cat.Databases {
		rows = append(rows, []string{db.DBName, db.ID, db.InstanceID, strings.Join(db.Domains, ",")})
	}
	res := Result{Columns: []string{"database", "id", "instance_id", "domains"}, Rows: rows}
	if *jsonOut {
		raw, err := client.do(context.Background(), "GET", "/query/catalog", nil)
		if err != nil {
			fmt.Fprintln(errOut, err.Error())
			return 1
		}
		res.Raw = raw
	}
	if err := WriteResult(out, res, *jsonOut); err != nil {
		fmt.Fprintln(errOut, err.Error())
		return 1
	}
	return 0
}

func cmdTables(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("tables", flag.ContinueOnError)
	fs.SetOutput(errOut)
	db := fs.String("database", "", "库名、id 或 域名/库名")
	jsonOut := fs.Bool("json", false, "输出接口原文")
	url, token := authFlags(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	client, ws, code := openReady(*url, *token, errOut)
	if code != 0 {
		return code
	}
	name := firstNonEmpty(*db, ws.Database)
	id, err := resolveDB(client, name)
	if err != nil {
		fmt.Fprintln(errOut, err.Error())
		return 1
	}
	if *jsonOut {
		raw, err := client.do(context.Background(), "GET", "/databases/"+neturl.PathEscape(id)+"/tables", nil)
		if err != nil {
			fmt.Fprintln(errOut, err.Error())
			return 1
		}
		return writeRaw(out, errOut, raw)
	}
	tables, err := client.Tables(context.Background(), id)
	if err != nil {
		fmt.Fprintln(errOut, err.Error())
		return 1
	}
	rows := make([][]string, len(tables))
	for i, name := range tables {
		rows[i] = []string{name}
	}
	if err := WriteResult(out, Result{Columns: []string{"table"}, Rows: rows}, false); err != nil {
		fmt.Fprintln(errOut, err.Error())
		return 1
	}
	return 0
}

func cmdQuery(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("query", flag.ContinueOnError)
	fs.SetOutput(errOut)
	db := fs.String("database", "", "库名、id 或 域名/库名")
	sql := fs.String("sql", "", "只读 SQL")
	file := fs.String("f", "", "SQL 文件")
	jsonOut := fs.Bool("json", false, "输出接口原文")
	url, token := authFlags(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	statement := strings.TrimSpace(*sql)
	if strings.TrimSpace(*file) != "" {
		body, err := os.ReadFile(*file)
		if err != nil {
			fmt.Fprintln(errOut, err.Error())
			return 1
		}
		statement = string(body)
	}
	if strings.TrimSpace(statement) == "" {
		fmt.Fprintln(errOut, "请用 --sql 或 -f 提供 SQL")
		return 2
	}
	client, ws, code := openReady(*url, *token, errOut)
	if code != 0 {
		return code
	}
	id, err := resolveDB(client, firstNonEmpty(*db, ws.Database))
	if err != nil {
		fmt.Fprintln(errOut, err.Error())
		return 1
	}
	res, err := client.Query(context.Background(), id, statement)
	if err != nil {
		fmt.Fprintln(errOut, err.Error())
		return 1
	}
	if err := WriteResult(out, res, *jsonOut); err != nil {
		fmt.Fprintln(errOut, err.Error())
		return 1
	}
	return 0
}

func cmdInstances(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("instances", flag.ContinueOnError)
	fs.SetOutput(errOut)
	engine := fs.String("engine", "", "redis 或 kafka")
	jsonOut := fs.Bool("json", false, "输出接口原文")
	url, token := authFlags(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *engine != "redis" && *engine != "kafka" {
		fmt.Fprintln(errOut, "请用 --engine redis 或 --engine kafka")
		return 2
	}
	client, code := openClient(*url, *token, errOut)
	if code != 0 {
		return code
	}
	list, err := client.Instances(context.Background(), *engine)
	if err != nil {
		fmt.Fprintln(errOut, err.Error())
		return 1
	}
	rows := make([][]string, len(list))
	for i, it := range list {
		rows[i] = []string{it.Name, it.ID, it.DBType, it.IDC}
	}
	res := Result{Columns: []string{"name", "id", "db_type", "idc"}, Rows: rows}
	if *jsonOut {
		raw, err := client.do(context.Background(), "GET", "/query/catalog?engine="+*engine, nil)
		if err != nil {
			fmt.Fprintln(errOut, err.Error())
			return 1
		}
		res.Raw = raw
	}
	if err := WriteResult(out, res, *jsonOut); err != nil {
		fmt.Fprintln(errOut, err.Error())
		return 1
	}
	return 0
}

func cmdRedis(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("redis", flag.ContinueOnError)
	fs.SetOutput(errOut)
	instance := fs.String("instance", "", "实例名或 id")
	db := fs.String("db", "0", "库序号")
	command := fs.String("command", "", "只读命令")
	jsonOut := fs.Bool("json", false, "输出接口原文")
	url, token := authFlags(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*command) == "" {
		fmt.Fprintln(errOut, "请用 --command 提供 Redis 命令")
		return 2
	}
	client, ws, code := openReady(*url, *token, errOut)
	if code != 0 {
		return code
	}
	id, err := resolveInstance(client, firstNonEmpty(*instance, ws.Instance), "redis")
	if err != nil {
		fmt.Fprintln(errOut, err.Error())
		return 1
	}
	res, err := client.Redis(context.Background(), id, *db, *command)
	if err != nil {
		fmt.Fprintln(errOut, err.Error())
		return 1
	}
	if err := WriteResult(out, res, *jsonOut); err != nil {
		fmt.Fprintln(errOut, err.Error())
		return 1
	}
	return 0
}

func cmdKafka(args []string, out, errOut io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(errOut, "用法：keeplus kafka topics|messages")
		return 2
	}
	switch args[0] {
	case "topics":
		return cmdKafkaTopics(args[1:], out, errOut)
	case "messages":
		return cmdKafkaMessages(args[1:], out, errOut)
	default:
		fmt.Fprintln(errOut, "用法：keeplus kafka topics|messages")
		return 2
	}
}

func cmdKafkaTopics(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("kafka topics", flag.ContinueOnError)
	fs.SetOutput(errOut)
	instance := fs.String("instance", "", "实例名或 id")
	jsonOut := fs.Bool("json", false, "输出接口原文")
	url, token := authFlags(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	client, ws, code := openReady(*url, *token, errOut)
	if code != 0 {
		return code
	}
	id, err := resolveInstance(client, firstNonEmpty(*instance, ws.Instance), "kafka")
	if err != nil {
		fmt.Fprintln(errOut, err.Error())
		return 1
	}
	res, err := client.KafkaTopics(context.Background(), id)
	if err != nil {
		fmt.Fprintln(errOut, err.Error())
		return 1
	}
	if err := WriteResult(out, res, *jsonOut); err != nil {
		fmt.Fprintln(errOut, err.Error())
		return 1
	}
	return 0
}

func cmdKafkaMessages(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("kafka messages", flag.ContinueOnError)
	fs.SetOutput(errOut)
	instance := fs.String("instance", "", "实例名或 id")
	topic := fs.String("topic", "", "主题")
	limit := fs.Int("limit", 20, "条数")
	jsonOut := fs.Bool("json", false, "输出接口原文")
	url, token := authFlags(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*topic) == "" {
		fmt.Fprintln(errOut, "请用 --topic 指定主题")
		return 2
	}
	client, ws, code := openReady(*url, *token, errOut)
	if code != 0 {
		return code
	}
	id, err := resolveInstance(client, firstNonEmpty(*instance, ws.Instance), "kafka")
	if err != nil {
		fmt.Fprintln(errOut, err.Error())
		return 1
	}
	res, err := client.KafkaMessages(context.Background(), id, *topic, *limit)
	if err != nil {
		fmt.Fprintln(errOut, err.Error())
		return 1
	}
	if err := WriteResult(out, res, *jsonOut); err != nil {
		fmt.Fprintln(errOut, err.Error())
		return 1
	}
	return 0
}

func cmdShell(args []string, in io.Reader, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("shell", flag.ContinueOnError)
	fs.SetOutput(errOut)
	db := fs.String("database", "", "库名、id 或 域名/库名")
	instance := fs.String("instance", "", "实例名或 id")
	url, token := authFlags(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	client, ws, code := openReady(*url, *token, errOut)
	if code != 0 {
		return code
	}
	session := NewSession(firstNonEmpty(*db, ws.Database), firstNonEmpty(*instance, ws.Instance))
	if err := RunShell(context.Background(), client, session, in, out); err != nil {
		fmt.Fprintln(errOut, err.Error())
		return 1
	}
	return 0
}

func authFlags(fs *flag.FlagSet) (*string, *string) {
	url := fs.String("url", "", "平台地址，覆盖已登录配置")
	token := fs.String("token", "", "访问令牌，覆盖已登录配置")
	return url, token
}

func openClient(flagURL, flagToken string, errOut io.Writer) (*HTTP, int) {
	home, err := homeDir()
	if err != nil {
		fmt.Fprintln(errOut, err.Error())
		return nil, 1
	}
	url, token, err := ResolveAuth(home, flagURL, flagToken)
	if err != nil {
		fmt.Fprintln(errOut, err.Error())
		return nil, 1
	}
	client, err := NewHTTP(url, token)
	if err != nil {
		fmt.Fprintln(errOut, err.Error())
		return nil, 1
	}
	return client, 0
}

func openReady(flagURL, flagToken string, errOut io.Writer) (*HTTP, Workspace, int) {
	client, code := openClient(flagURL, flagToken, errOut)
	if code != 0 {
		return nil, Workspace{}, code
	}
	cwd, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(errOut, err.Error())
		return nil, Workspace{}, 1
	}
	ws, err := FindWorkspace(cwd)
	if err != nil {
		fmt.Fprintln(errOut, err.Error())
		return nil, Workspace{}, 1
	}
	return client, ws, 0
}

func resolveDB(client *HTTP, name string) (string, error) {
	cat, err := client.Catalog(context.Background())
	if err != nil {
		return "", err
	}
	return ResolveDatabase(cat.Databases, name)
}

func resolveInstance(client *HTTP, name, engine string) (string, error) {
	list, err := client.Instances(context.Background(), engine)
	if err != nil {
		return "", err
	}
	return ResolveInstance(list, name)
}

func writeRaw(out, errOut io.Writer, raw []byte) int {
	if err := WriteResult(out, Result{Raw: raw}, true); err != nil {
		fmt.Fprintln(errOut, err.Error())
		return 1
	}
	return 0
}

const usageText = `keeplus 用个人访问令牌查询平台上已授权的库。

  keeplus auth login --url <平台地址>
  keeplus catalog
  keeplus tables --database <库名、id 或 域名/库名>
  keeplus query --database <库名、id 或 域名/库名> --sql "<只读 SQL>"
  keeplus compare --left <环境或域名>/<库名> --right <环境或域名>/<库名>
  keeplus instances --engine redis|kafka
  keeplus redis --instance <实例> --db 0 --command "GET k"
  keeplus kafka topics --instance <实例>
  keeplus kafka messages --instance <实例> --topic <主题>
  keeplus shell
`
