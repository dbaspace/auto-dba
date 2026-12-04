package store

import (
	"os"
	"testing"

	"github.com/google/uuid"
)

func TestFreezeRoleGrantsForCount(t *testing.T) {
	if freezeRoleGrantsForCount(0) {
		t.Fatal("空的角色菜单表应继续做首次授权")
	}
	if !freezeRoleGrantsForCount(1) {
		t.Fatal("已有绑定时应冻结自动勾选")
	}
}

func TestFrozenGrantDoesNotTouchDatabase(t *testing.T) {
	d := &DB{}
	d.freezeRoleGrants = true
	if err := d.GrantMenuFollowingParent("m-child", "m-parent"); err != nil {
		t.Fatal(err)
	}
	if err := d.GrantMenuToAllRoles("m-child"); err != nil {
		t.Fatal(err)
	}
	if err := d.grantMenuToRoleCode("m-child", "admin"); err != nil {
		t.Fatal(err)
	}
	if err := d.grantMyAccessTokensToQueryRoles(); err != nil {
		t.Fatal(err)
	}
}

func TestExistingRoleGrantStaysUntouched(t *testing.T) {
	dsn := os.Getenv("AUTO_DBA_TEST_DSN")
	if dsn == "" {
		t.Skip("set AUTO_DBA_TEST_DSN to run")
	}
	d, err := Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })

	parentID := "m-test-parent-" + uuid.NewString()[:8]
	childID := "m-test-child-" + uuid.NewString()[:8]
	role := &Role{Name: "冻结测试", Code: "freeze_" + uuid.NewString()[:8], Description: "临时"}
	if err := d.CreateRole(role); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.Exec(`DELETE FROM tbl_role_menus WHERE role_id=? OR menu_id IN (?,?)`, role.ID, parentID, childID)
		_, _ = d.Exec(`DELETE FROM tbl_menus WHERE id IN (?,?)`, parentID, childID)
		_, _ = d.Exec(`DELETE FROM tbl_roles WHERE id=?`, role.ID)
	})
	for _, m := range []*Menu{
		{ID: parentID, Title: "父菜单", Path: "/test/" + parentID, Enabled: true},
		{ID: childID, ParentID: parentID, Title: "子菜单", Path: "/test/" + childID, Enabled: true},
	} {
		if err := d.CreateMenu(m); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.Exec(`INSERT INTO tbl_role_menus(role_id, menu_id) VALUES(?,?)`, role.ID, parentID); err != nil {
		t.Fatal(err)
	}

	restore, err := d.freezeExistingRoleGrants()
	if err != nil {
		t.Fatal(err)
	}
	if err := d.GrantMenuFollowingParent(childID, parentID); err != nil {
		t.Fatal(err)
	}
	if err := d.GrantMenuToAllRoles(childID); err != nil {
		t.Fatal(err)
	}
	ids, err := d.ListRoleMenuIDs(role.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != parentID {
		t.Fatalf("冻结后应只保留父菜单，得到 %#v", ids)
	}
	restore()

	if err := d.GrantMenuFollowingParent(childID, parentID); err != nil {
		t.Fatal(err)
	}
	ids, err = d.ListRoleMenuIDs(role.ID)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, id := range ids {
		seen[id] = true
	}
	if !seen[parentID] || !seen[childID] {
		t.Fatalf("未冻结时应补上子菜单，得到 %#v", ids)
	}
}
