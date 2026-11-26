package keepluscli

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strings"
)

// LoginOptions 是 keeplus auth login 的输入。
type LoginOptions struct {
	Home      string
	URL       string
	Token     string
	Workspace string
	In        io.Reader
	Out       io.Writer
}

// Login 验证令牌后写入主目录。验证失败不保存配置，也不写工作区规则。
func Login(ctx context.Context, opt LoginOptions) error {
	url := strings.TrimSpace(opt.URL)
	if url == "" {
		return fmt.Errorf("请填写 --url")
	}
	token := strings.TrimSpace(opt.Token)
	if token == "" {
		fmt.Fprint(opt.Out, "粘贴个人访问令牌：")
		line, err := bufio.NewReader(opt.In).ReadString('\n')
		if err != nil && len(strings.TrimSpace(line)) == 0 {
			return fmt.Errorf("未读取到访问令牌")
		}
		token = strings.TrimSpace(line)
	}
	if token == "" {
		return fmt.Errorf("未读取到访问令牌")
	}
	client, err := NewHTTP(url, token)
	if err != nil {
		return err
	}
	cat, err := client.Catalog(ctx)
	if err != nil {
		return err
	}
	if err := SaveSettings(opt.Home, Settings{URL: url, Token: token}); err != nil {
		return err
	}
	workspace := strings.TrimSpace(opt.Workspace)
	if workspace == "" {
		return fmt.Errorf("未指定工作区")
	}
	if err := WriteWorkspaceRule(workspace); err != nil {
		return err
	}
	_, err = fmt.Fprintf(opt.Out, "已登录，可见库 %d 个。Cursor 规则与 Codex 说明已写入 %s\n", len(cat.Databases), workspace)
	return err
}
