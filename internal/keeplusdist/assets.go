package keeplusdist

import (
	"fmt"
	"os"
	"path/filepath"
)

// Asset 是一份可下载的 keeplus。Name 同时是文件名。
type Asset struct {
	Name   string `json:"name"`
	Label  string `json:"label"`
	Exists bool   `json:"exists"`
	Size   int64  `json:"size"`
}

type spec struct {
	Name  string
	Label string
}

var specs = []spec{
	{Name: "keeplus-darwin-amd64", Label: "macOS Intel"},
	{Name: "keeplus-darwin-arm64", Label: "macOS Apple 芯片"},
	{Name: "keeplus-linux-amd64", Label: "Linux amd64"},
	{Name: "keeplus-linux-arm64", Label: "Linux arm64"},
}

// DefaultRoots 按工作目录、可执行文件目录及其上一级查找 assets/keeplus。
func DefaultRoots() []string {
	var dirs []string
	seen := map[string]bool{}
	add := func(dir string) {
		dir = filepath.Clean(dir)
		if dir == "" || seen[dir] {
			return
		}
		seen[dir] = true
		dirs = append(dirs, filepath.Join(dir, "assets", "keeplus"))
	}
	if wd, err := os.Getwd(); err == nil {
		add(wd)
	}
	if exe, err := os.Executable(); err == nil {
		exeDir := filepath.Dir(exe)
		add(exeDir)
		add(filepath.Dir(exeDir))
	}
	return dirs
}

func allowed(name string) (spec, bool) {
	for _, s := range specs {
		if s.Name == name {
			return s, true
		}
	}
	return spec{}, false
}

// List 返回四份命令是否已放在平台目录里。
func List(roots []string) []Asset {
	out := make([]Asset, 0, len(specs))
	for _, s := range specs {
		it := Asset{Name: s.Name, Label: s.Label}
		if p := find(roots, s.Name); p != "" {
			if st, err := os.Stat(p); err == nil && !st.IsDir() {
				it.Exists = true
				it.Size = st.Size()
			}
		}
		out = append(out, it)
	}
	return out
}

// Open 只打开允许的文件名。找不到时返回错误。
func Open(roots []string, name string) (string, error) {
	if _, ok := allowed(name); !ok {
		return "", fmt.Errorf("未知的 keeplus 文件")
	}
	p := find(roots, name)
	if p == "" {
		return "", fmt.Errorf("本机平台未附带该版本的 keeplus")
	}
	return p, nil
}

func find(roots []string, name string) string {
	if _, ok := allowed(name); !ok {
		return ""
	}
	for _, root := range roots {
		p := filepath.Join(root, name)
		st, err := os.Stat(p)
		if err == nil && !st.IsDir() {
			return p
		}
	}
	return ""
}
