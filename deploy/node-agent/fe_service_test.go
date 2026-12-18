package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestManagedFEService(t *testing.T) {
	root := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	r := feServiceRequest{Unit: "fe-9030", Home: "/home/dorisdb_base_etl/fe", Owner: "change-1"}
	t.Setenv("PATH", root)
	t.Setenv("ROOT", root)
	must(os.MkdirAll(filepath.Join(root, "etc/systemd/system"), 0755))
	must(os.WriteFile(filepath.Join(root, "systemctl"), []byte(`#!/bin/sh
case "$1" in
daemon-reload) exit "${FAIL:-0}";;
show)
 case "$3" in
 ActiveState) echo ActiveState=inactive;echo MainPID=0;;
 ExecStart)
 cmd=/home/dorisdb_base_etl/fe/bin/start_fe.sh
 if [ -f "$ROOT/run/systemd/system/fe-9030.service.d/90-auto-dba-bootstrap.conf" ]; then cmd="$cmd --helper 10.1.1.1:9010"; fi
 echo Type=simple
 echo "ExecStart={ path=/foo ; argv[]=$cmd ; }"
 ;;
 esac;;
*) exit 2;;
esac
`), 0755))
	run := func(action string) error { r.Action = action; _, e := r.apply(root); return e }
	must(run("prepare"))
	path := filepath.Join(root, "etc/systemd/system/fe-9030.service")
	read := func(path string) string { b, e := os.ReadFile(path); must(e); return string(b) }
	unit := read(path)
	if strings.Contains(unit, "--") || strings.Contains(unit, "forking") || !strings.Contains(unit, "LimitNOFILE=1000000") || !strings.Contains(unit, "ExecStart="+r.Home+"/bin/start_fe.sh\n") {
		t.Fatal(unit)
	}
	r.Helper = "10.1.1.1:9010"
	must(run("arm"))
	temp := filepath.Join(root, "run/systemd/system/fe-9030.service.d/90-auto-dba-bootstrap.conf")
	if body := read(temp); strings.Contains(body, "--daemon") || !strings.Contains(body, "--helper "+r.Helper) {
		t.Fatal(body)
	}
	r.Owner = "other"
	if run("clean") == nil {
		t.Fatal("removed other change")
	}
	r.Owner = "change-1"
	must(run("clean"))
	if _, err := os.Stat(temp); !os.IsNotExist(err) || read(path) != unit {
		t.Fatal("cleanup failed")
	}
	legacy := "[Unit]\nDescription=StarRocks FE follower\nAfter=network.target\n[Service]\nType=forking\nExecStart=" + r.Home + "/bin/start_fe.sh --helper 10.1.1.1:9010 --daemon\nRestart=on-failure\n[Install]\nWantedBy=multi-user.target\n"
	must(os.WriteFile(path, []byte(legacy+"# custom"), 0644))
	if run("repair") == nil || read(path) != legacy+"# custom" {
		t.Fatal("overwrote custom unit")
	}
	must(os.WriteFile(path, []byte(legacy), 0644))
	t.Setenv("FAIL", "1")
	if run("repair") == nil || read(path) != legacy {
		t.Fatal("reload failure did not restore original")
	}
	t.Setenv("FAIL", "0")
	must(run("repair"))
	backups, _ := filepath.Glob(path + ".bak.*")
	if len(backups) != 2 || read(backups[0]) != legacy || read(path) != unit {
		t.Fatal("repair failed")
	}
}
