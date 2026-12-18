package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// Only return selected paths and version data. Unit arguments and process
// environments can contain credentials and must never leave the host.
type feInspection struct {
	Home     string `json:"home"`
	Source   string `json:"source"`
	State    string `json:"state"`
	PID      int    `json:"pid"`
	Java     string `json:"java"`
	Major    int    `json:"major"`
	Verified bool   `json:"verified"`
	Conflict bool   `json:"conflict"`
}

var feStartPath = regexp.MustCompile(`(?:^|[ =])(/[A-Za-z0-9_./+-]+/fe)/bin/start_fe\.sh(?:[ ;}]|$)`)

func validFEHome(home string) bool {
	if !fePathRE.MatchString(home) || filepath.Clean(home) != home || filepath.Base(home) != "fe" || home == "/fe" {
		return false
	}
	for _, f := range []string{"bin/start_fe.sh", "conf/fe.conf", "lib"} {
		st, err := os.Stat(filepath.Join(home, f))
		if err != nil || (f == "lib" && !st.IsDir()) || (f != "lib" && !st.Mode().IsRegular()) {
			return false
		}
	}
	return true
}
func inspectUnit(output, candidate string) feInspection {
	var r feInspection
	for _, line := range strings.Split(output, "\n") {
		k, v, _ := strings.Cut(line, "=")
		switch k {
		case "ExecStart":
			if m := feStartPath.FindStringSubmatch(v); m != nil {
				r.Home = m[1]
				r.Source = "systemd"
			}
		case "ActiveState":
			r.State = v
		case "MainPID":
			r.PID, _ = strconv.Atoi(v)
		}
	}
	if r.PID > 0 {
		proc := "/proc/" + strconv.Itoa(r.PID)
		b, _ := os.ReadFile(proc + "/environ")
		for _, kv := range strings.Split(string(b), "\x00") {
			k, h, _ := strings.Cut(kv, "=")
			if (k == "STARROCKS_HOME" || k == "DORIS_HOME") && validFEHome(h) {
				if r.Home == "" {
					r.Home = h
					r.Source = "进程"
				} else {
					a, _ := filepath.EvalSymlinks(r.Home)
					b, _ := filepath.EvalSymlinks(h)
					r.Conflict = a != b
				}
			}
		}
		exe, _ := os.Readlink(proc + "/exe")
		if filepath.Base(exe) == "java" {
			r.Java = exe
			data, _ := os.ReadFile(filepath.Join(filepath.Dir(filepath.Dir(exe)), "release"))
			for _, line := range strings.Split(string(data), "\n") {
				if strings.HasPrefix(line, "JAVA_VERSION=") {
					r.Major, _ = parseJavaVersion("java version " + strings.TrimPrefix(line, "JAVA_VERSION="))
					break
				}
			}
		}
	}
	if r.Home == "" && validFEHome(candidate) {
		r.Home = candidate
		r.Source = "文件校验"
	}
	r.Verified = !r.Conflict && validFEHome(r.Home)
	return r
}
func handleFEInspect(w http.ResponseWriter, r *http.Request) {
	var req feServiceRequest
	if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&req) != nil || !feUnitRE.MatchString(req.Unit) {
		http.Error(w, "invalid unit", 400)
		return
	}
	out, _ := feCtl("show", "-p", "ExecStart", "-p", "ActiveState", "-p", "MainPID", req.Unit+".service")
	writeJSON(w, 200, inspectUnit(out, req.Home))
}
