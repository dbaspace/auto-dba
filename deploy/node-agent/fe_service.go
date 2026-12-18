package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

type feServiceRequest struct {
	Unit   string `json:"unit"`
	Home   string `json:"home"`
	Action string `json:"action"`
	Helper string `json:"helper"`
	Owner  string `json:"owner"`
}

var feServiceMu sync.Mutex
var feUnitRE = regexp.MustCompile(`^fe-[0-9]{1,5}$`)
var fePathRE = regexp.MustCompile(`^/[a-zA-Z0-9_./+-]+$`)
var feTokenRE = regexp.MustCompile(`^[a-zA-Z0-9_.-]+$`)

func (r feServiceRequest) validate() error {
	if !feUnitRE.MatchString(r.Unit) || !fePathRE.MatchString(r.Home) || filepath.Clean(r.Home) != r.Home || !feTokenRE.MatchString(r.Owner) {
		return fmt.Errorf("非法 FE 单元、目录或变更编号")
	}
	if r.Helper != "" {
		host, port, err := net.SplitHostPort(r.Helper)
		p, x := strconv.ParseUint(port, 10, 16)
		if err != nil || x != nil || p == 0 || (!feTokenRE.MatchString(host) && net.ParseIP(host) == nil) {
			return fmt.Errorf("无效的 helper 地址")
		}
	}
	return nil
}

func (r feServiceRequest) template() string {
	return fmt.Sprintf(`[Unit]
Description=%s service
After=syslog.target network.target remote-fs.target nss-lookup.target
[Service]
LimitNOFILE=1000000
#LimitCORE=infinity
LimitSTACK=10485760
User=root
ExecStart=%s/bin/start_fe.sh
Restart=always
RestartSec=15s
[Install]
WantedBy=multi-user.target
`, r.Unit, r.Home)
}

func (r feServiceRequest) legacy(body string) bool {
	c := strings.TrimSpace(body)
	fixed := fmt.Sprintf("[Unit]\nDescription=StarRocks FE follower\nAfter=network.target\n[Service]\nType=forking\nExecStart=%s/bin/start_fe.sh --helper ", r.Home)
	if strings.HasPrefix(c, fixed) {
		const suffix = " --daemon\nRestart=on-failure\n[Install]\nWantedBy=multi-user.target"
		if !strings.HasSuffix(c, suffix) {
			return false
		}
		r.Helper = strings.TrimSuffix(strings.TrimPrefix(c, fixed), suffix)
		return r.Helper != "" && r.validate() == nil
	}
	return c == fmt.Sprintf("[Unit]\nDescription=StarRocks FE %s\nAfter=network.target\n\n[Service]\nType=forking\nExecStart=%s/bin/start_fe.sh --daemon\nExecStop=%s/bin/stop_fe.sh\nRestart=on-failure\nLimitNOFILE=65535\n\n[Install]\nWantedBy=multi-user.target", strings.TrimPrefix(r.Unit, "fe-"), r.Home, r.Home)
}

func writeFEFile(path, body string) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".auto-dba-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.WriteString(body); err == nil {
		err = f.Chmod(0644)
	}
	if x := f.Close(); err == nil {
		err = x
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func feCtl(args ...string) (string, error) {
	b, err := exec.Command("systemctl", args...).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("systemctl %s: %w %s", strings.Join(args, " "), err, b)
	}
	return strings.TrimSpace(string(b)), nil
}

func (r feServiceRequest) reload(helper string) error {
	if _, err := feCtl("daemon-reload"); err != nil {
		return err
	}
	got, err := feCtl("show", "-p", "ExecStart", "-p", "Type", r.Unit+".service")
	if err != nil {
		return err
	}
	want := r.Home + "/bin/start_fe.sh"
	if helper != "" {
		want += " --helper " + helper
	}
	if !strings.Contains(got, "Type=simple") || !strings.Contains(got, "argv[]="+want+" ;") || strings.Count(got, "argv[]=") != 1 {
		return fmt.Errorf("生效的 FE 启动命令与预期不符，请检查 systemd drop-in: %s", got)
	}
	return nil
}

func (r feServiceRequest) apply(root string) (string, error) {
	if err := r.validate(); err != nil {
		return "", err
	}
	unit := r.Unit + ".service"
	path := filepath.Join(root, "etc/systemd/system", unit)
	dir := filepath.Join(root, "run/systemd/system", unit+".d")
	temp := dir + "/90-auto-dba-bootstrap.conf"
	marker := "# auto-dba " + r.Owner + "\n"
	prev, x := os.ReadFile(temp)
	if x != nil && !os.IsNotExist(x) {
		return "", x
	}
	if x == nil && !strings.HasPrefix(string(prev), marker) {
		return "", fmt.Errorf("存在其他变更的临时启动配置")
	}
	if r.Action == "clean" {
		if x == nil {
			if err := os.Remove(temp); err != nil {
				return "", err
			}
		}
		return "", r.reload("")
	}
	body, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return "", err
	}
	permanent := r.template()
	if r.Action == "repair" {
		if string(body) == permanent {
			return "已是标准模板", r.reload("")
		}
		if !r.legacy(string(body)) {
			return "", fmt.Errorf("不是平台旧版 FE 模板，保留自定义配置")
		}
		backup := path + ".bak." + strconv.FormatInt(time.Now().UnixNano(), 10)
		if err = writeFEFile(backup, string(body)); err != nil {
			return "", err
		}
		if err = writeFEFile(path, permanent); err != nil {
			return "", err
		}
		if err = r.reload(""); err != nil {
			restore := writeFEFile(path, string(body))
			_, reload := feCtl("daemon-reload")
			return "", fmt.Errorf("%w，备份 %s，恢复结果 %v / %v", err, backup, restore, reload)
		}
		return "已备份至 " + backup + "，未重启服务", nil
	}
	if r.Action == "prepare" || r.Action == "check" || r.Action == "inspect" {
		if r.Action == "inspect" {
			if err == nil {
				state, e := feCtl("show", "-p", "ActiveState", unit)
				if e != nil {
					return "", e
				}
				if state != "ActiveState=inactive" && state != "ActiveState=failed" {
					return "", fmt.Errorf("目标服务没有停止：%s", state)
				}
			}
			if e := r.checkPID(); e != nil {
				return "", e
			}
		}
		if err == nil && string(body) != permanent {
			return "", fmt.Errorf("已有旧版或自定义服务，未覆盖 %s，请先核对或修复", path)
		}
		if _, x := os.Lstat(path); os.IsNotExist(x) {
			for _, base := range []string{"/run/systemd/system/", "/usr/lib/systemd/system/", "/lib/systemd/system/"} {
				if _, x = os.Stat(filepath.Join(root, base, unit)); x == nil {
					return "", fmt.Errorf("已存在同名服务 %s", base+unit)
				}
			}
		}
		if r.Action != "prepare" {
			return "ok", nil
		}
		if err != nil {
			if err = writeFEFile(path, permanent); err != nil {
				return "", err
			}
		}
		return "", r.reload("")
	}
	if string(body) != permanent {
		return "", fmt.Errorf("FE 服务模板不匹配")
	}
	state, err := feCtl("show", "-p", "ActiveState", "-p", "MainPID", unit)
	if err != nil {
		return "", err
	}
	active := strings.Contains(state, "ActiveState=active") && regexp.MustCompile(`(?m)^MainPID=[1-9][0-9]*$`).MatchString(state)
	if r.Action == "verify" {
		if !active {
			return "", fmt.Errorf("FE 主进程未由 systemd 管理: %s", state)
		}
		return state, nil
	}
	if r.Action != "arm" {
		return "", fmt.Errorf("无效操作")
	}
	if active {
		return "active", nil
	}
	if !strings.Contains(state, "ActiveState=failed") && !strings.Contains(state, "ActiveState=inactive") {
		return "", fmt.Errorf("服务状态变化中 %s", state)
	}
	if err := r.checkPID(); err != nil {
		return "", err
	}
	if r.Helper != "" {
		if err = os.MkdirAll(dir, 0755); err != nil {
			return "", err
		}
		if err = writeFEFile(temp, marker+"[Service]\nExecStart=\nExecStart="+r.Home+"/bin/start_fe.sh --helper "+r.Helper+"\nRestart=no\n"); err != nil {
			return "", err
		}
	}
	return "start", r.reload(r.Helper)
}

func handleFEService(w http.ResponseWriter, r *http.Request) {
	var req feServiceRequest
	if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&req) != nil {
		http.Error(w, "invalid request", 400)
		return
	}
	if *dryRun {
		http.Error(w, "agent dry run", 409)
		return
	}
	feServiceMu.Lock()
	defer feServiceMu.Unlock()
	msg, err := req.apply("/")
	if err != nil {
		writeJSON(w, 409, map[string]any{"ok": false, "message": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "message": msg})
}

func (r feServiceRequest) checkPID() error {
	raw, e := os.ReadFile(filepath.Join(r.Home, "bin/fe.pid"))
	if os.IsNotExist(e) {
		return nil
	}
	if e != nil {
		return e
	}
	if pid, x := strconv.Atoi(strings.TrimSpace(string(raw))); x == nil && pid > 0 {
		if _, x = os.Stat(fmt.Sprintf("/proc/%d", pid)); !os.IsNotExist(x) {
			return fmt.Errorf("FE PID %d 仍在运行，禁止重复启动", pid)
		}
	}
	return nil
}
