package keepluscli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// Settings 是主目录里的登录信息。
type Settings struct {
	URL   string `yaml:"url"`
	Token string `yaml:"token"`
}

// Workspace 是项目目录里的默认库，不包含令牌。
type Workspace struct {
	Database string `yaml:"database"`
	Instance string `yaml:"instance"`
}

// ConfigPath 返回主目录配置文件路径。
func ConfigPath(home string) string {
	return filepath.Join(home, ".keeplus", "config.yaml")
}

// LoadSettings 读取主目录配置。文件不存在时返回空配置。
func LoadSettings(home string) (Settings, error) {
	raw, err := os.ReadFile(ConfigPath(home))
	if err != nil {
		if os.IsNotExist(err) {
			return Settings{}, nil
		}
		return Settings{}, err
	}
	var s Settings
	if err := yaml.Unmarshal(raw, &s); err != nil {
		return Settings{}, err
	}
	s.URL = strings.TrimSpace(s.URL)
	s.Token = strings.TrimSpace(s.Token)
	return s, nil
}

// SaveSettings 以 0600 写入登录信息。仅在验证成功后调用。
func SaveSettings(home string, s Settings) error {
	dir := filepath.Join(home, ".keeplus")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	body, err := yaml.Marshal(Settings{URL: strings.TrimSpace(s.URL), Token: strings.TrimSpace(s.Token)})
	if err != nil {
		return err
	}
	path := ConfigPath(home)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, body, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// FindWorkspace 从目录向上查找 .keeplus.yaml。其中的 token 会被忽略。
func FindWorkspace(start string) (Workspace, error) {
	dir := start
	if dir == "" {
		var err error
		dir, err = os.Getwd()
		if err != nil {
			return Workspace{}, err
		}
	}
	for {
		path := filepath.Join(dir, ".keeplus.yaml")
		raw, err := os.ReadFile(path)
		if err == nil {
			var file struct {
				Database string `yaml:"database"`
				Instance string `yaml:"instance"`
				Token    string `yaml:"token"`
			}
			if err := yaml.Unmarshal(raw, &file); err != nil {
				return Workspace{}, err
			}
			_ = file.Token
			return Workspace{
				Database: strings.TrimSpace(file.Database),
				Instance: strings.TrimSpace(file.Instance),
			}, nil
		}
		if !os.IsNotExist(err) {
			return Workspace{}, err
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return Workspace{}, nil
		}
		dir = parent
	}
}

// ResolveAuth 按标志、环境变量、主目录的顺序决定地址和令牌。
func ResolveAuth(home, flagURL, flagToken string) (string, string, error) {
	file, err := LoadSettings(home)
	if err != nil {
		return "", "", err
	}
	url := firstNonEmpty(flagURL, os.Getenv("KEEPLUS_URL"), file.URL)
	token := firstNonEmpty(flagToken, os.Getenv("KEEPLUS_TOKEN"), file.Token)
	return strings.TrimSpace(url), strings.TrimSpace(token), nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func homeDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return "", fmt.Errorf("无法确定用户主目录")
	}
	return home, nil
}
