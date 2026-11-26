package keepluscli

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strings"
)

// Session 是交互 shell 的当前模式。
type Session struct {
	Mode     string
	Database string
	Instance string
	Topic    string
	buf      strings.Builder
}

// NewSession 从 SQL 模式开始。
func NewSession(database, instance string) *Session {
	return &Session{Mode: "sql", Database: database, Instance: instance}
}

// ExecuteLine 处理一行输入。done 为真时退出。空行在 SQL 模式提交已输入的语句。
func (s *Session) ExecuteLine(ctx context.Context, client Client, line string, out io.Writer) (done bool, err error) {
	line = strings.TrimRight(line, "\r")
	trim := strings.TrimSpace(line)
	if strings.HasPrefix(trim, `\`) {
		return s.meta(ctx, client, trim, out)
	}
	switch s.Mode {
	case "redis":
		if trim == "" {
			return false, nil
		}
		return false, s.runRedis(ctx, client, trim, out)
	case "kafka":
		return false, nil
	default:
		if trim == "" {
			sql := strings.TrimSpace(s.buf.String())
			s.buf.Reset()
			if sql == "" {
				return false, nil
			}
			return false, s.runSQL(ctx, client, sql, out)
		}
		if s.buf.Len() > 0 {
			s.buf.WriteByte('\n')
		}
		s.buf.WriteString(line)
		return false, nil
	}
}

func (s *Session) meta(ctx context.Context, client Client, line string, out io.Writer) (bool, error) {
	fields := strings.Fields(line)
	cmd := strings.ToLower(fields[0])
	arg := ""
	if len(fields) > 1 {
		arg = strings.Join(fields[1:], " ")
	}
	switch cmd {
	case `\q`:
		return true, nil
	case `\help`:
		_, err := fmt.Fprintln(out, shellHelp)
		return false, err
	case `\mode`:
		switch strings.ToLower(arg) {
		case "sql", "redis", "kafka":
			s.Mode = strings.ToLower(arg)
			s.buf.Reset()
			_, err := fmt.Fprintf(out, "当前模式：%s\n", s.Mode)
			return false, err
		default:
			return false, fmt.Errorf("模式应为 sql、redis 或 kafka")
		}
	case `\use`:
		s.Database = arg
		_, err := fmt.Fprintf(out, "当前库：%s\n", s.Database)
		return false, err
	case `\instance`:
		s.Instance = arg
		_, err := fmt.Fprintf(out, "当前实例：%s\n", s.Instance)
		return false, err
	case `\topic`:
		s.Topic = arg
		_, err := fmt.Fprintf(out, "当前主题：%s\n", s.Topic)
		return false, err
	case `\tables`:
		return false, s.runTables(ctx, client, out)
	case `\messages`:
		return false, s.runMessages(ctx, client, out)
	default:
		return false, fmt.Errorf("未知命令 %s，输入 \\help 查看", cmd)
	}
}

func (s *Session) runSQL(ctx context.Context, client Client, sql string, out io.Writer) error {
	id, err := s.databaseID(ctx, client)
	if err != nil {
		return err
	}
	res, err := client.Query(ctx, id, sql)
	if err != nil {
		return err
	}
	return WriteResult(out, res, false)
}

func (s *Session) runTables(ctx context.Context, client Client, out io.Writer) error {
	id, err := s.databaseID(ctx, client)
	if err != nil {
		return err
	}
	tables, err := client.Tables(ctx, id)
	if err != nil {
		return err
	}
	for _, name := range tables {
		if _, err := fmt.Fprintln(out, name); err != nil {
			return err
		}
	}
	return nil
}

func (s *Session) runRedis(ctx context.Context, client Client, command string, out io.Writer) error {
	id, err := s.instanceID(ctx, client, "redis")
	if err != nil {
		return err
	}
	res, err := client.Redis(ctx, id, "0", command)
	if err != nil {
		return err
	}
	return WriteResult(out, res, false)
}

func (s *Session) runMessages(ctx context.Context, client Client, out io.Writer) error {
	if strings.TrimSpace(s.Topic) == "" {
		return fmt.Errorf("请先用 \\topic 指定主题")
	}
	id, err := s.instanceID(ctx, client, "kafka")
	if err != nil {
		return err
	}
	res, err := client.KafkaMessages(ctx, id, s.Topic, 20)
	if err != nil {
		return err
	}
	return WriteResult(out, res, false)
}

func (s *Session) databaseID(ctx context.Context, client Client) (string, error) {
	if strings.TrimSpace(s.Database) == "" {
		return "", fmt.Errorf("请先用 \\use 指定数据库")
	}
	cat, err := client.Catalog(ctx)
	if err != nil {
		return "", err
	}
	return ResolveDatabase(cat.Databases, s.Database)
}

func (s *Session) instanceID(ctx context.Context, client Client, engine string) (string, error) {
	if strings.TrimSpace(s.Instance) == "" {
		return "", fmt.Errorf("请先用 \\instance 指定实例")
	}
	list, err := client.Instances(ctx, engine)
	if err != nil {
		return "", err
	}
	return ResolveInstance(list, s.Instance)
}

// Prompt 返回当前模式的提示符。
func (s *Session) Prompt() string {
	switch s.Mode {
	case "redis":
		return "keeplus/redis " + s.Instance + "> "
	case "kafka":
		return "keeplus/kafka " + s.Topic + "> "
	default:
		return "keeplus/sql " + s.Database + "> "
	}
}

// RunShell 从 in 读到结束或 \q。单行错误打印后继续。
func RunShell(ctx context.Context, client Client, session *Session, in io.Reader, out io.Writer) error {
	sc := bufio.NewScanner(in)
	buf := make([]byte, 0, 64*1024)
	sc.Buffer(buf, 1<<20)
	for {
		fmt.Fprint(out, session.Prompt())
		if !sc.Scan() {
			fmt.Fprintln(out)
			return sc.Err()
		}
		done, err := session.ExecuteLine(ctx, client, sc.Text(), out)
		if err != nil {
			fmt.Fprintln(out, err.Error())
		}
		if done {
			return nil
		}
	}
}

const shellHelp = `命令：
  \q                 退出
  \help              帮助
  \mode sql|redis|kafka
  \use <库>          切换 SQL 库
  \tables            列出当前库的表
  \instance <实例>   切换 Redis 或 Kafka 实例
  \topic <主题>      Kafka 主题
  \messages          拉取当前主题的消息
SQL 模式连续输入语句，空行提交。Redis 模式每行是一条命令。`
