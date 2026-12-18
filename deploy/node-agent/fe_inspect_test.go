package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestInspectFELayout(t *testing.T) {
	home := filepath.Join(t.TempDir(), "dorisdb_base_etl", "fe")
	for _, d := range []string{"bin", "lib", "conf"} {
		if err := os.MkdirAll(filepath.Join(home, d), 0755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"bin/start_fe.sh", "conf/fe.conf"} {
		if err := os.WriteFile(filepath.Join(home, f), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	r := inspectUnit(fmt.Sprintf("ActiveState=failed\nMainPID=0\nExecStart={ path=%s/bin/start_fe.sh ; argv[]=%s/bin/start_fe.sh --helper 127.0.0.1:9010 --daemon ; }", home, home), "/data/dorisdb/fe")
	if !r.Verified || r.Home != home || r.State != "failed" || r.Source != "systemd" {
		t.Fatal(r)
	}
	if inspectUnit("", "/data/dorisdb/fe").Verified {
		t.Fatal("unverified directory")
	}
	if inspectUnit("ExecStart={ path=/missing/fe/bin/start_fe.sh ; }", home).Verified {
		t.Fatal("ignored broken unit")
	}
}
