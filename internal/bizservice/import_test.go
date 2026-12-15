package bizservice

import "testing"

func TestParseImportJSONAndCSV(t *testing.T) {
	items, failed := ParseImport("services.json", `[
	  {"name":"订单","code":"order","owner":"alice","description":"说明","status":"active"},
	  {"name":"","status":"active"},
	  {"name":"坏状态","status":"gone"},
	  {"名称":"中文","状态":"已下线"}
	]`)
	if len(failed) != 2 || len(items) != 2 {
		t.Fatalf("items %+v failed %+v", items, failed)
	}
	if items[0].Name != "订单" || items[0].Code != "order" || items[0].Status != StatusActive {
		t.Fatalf("first %+v", items[0])
	}
	if items[1].Name != "中文" || items[1].Status != StatusRetired {
		t.Fatalf("zh %+v", items[1])
	}
	_, failed = ParseImport("x.json", `{"name":"订单"}`)
	if len(failed) != 1 || failed[0].Message != "JSON 须是对象数组" {
		t.Fatalf("not array %+v", failed)
	}

	items, failed = ParseImport("services.csv", "名称,标识,负责人,说明,状态\n订单,order,alice,说明,在用\n, ,,, \n坏,, , ,停用\n")
	if len(items) != 1 || items[0].Name != "订单" || items[0].Status != StatusActive || len(failed) != 1 {
		t.Fatalf("csv items %+v failed %+v", items, failed)
	}
}

func TestTakeImportsSkipsExistingAndDuplicate(t *testing.T) {
	items := []ImportItem{
		{Row: 1, Name: "订单", Code: "ord", Status: StatusActive},
		{Row: 2, Name: "订单", Status: StatusActive},
		{Row: 3, Name: "已有", Status: StatusActive},
		{Row: 4, Name: "新的", Code: "order", Status: StatusRetired},
		{Row: 5, Name: "支付", Code: "pay", Status: StatusActive},
	}
	create, res := TakeImports(items, map[string]struct{}{"已有": {}}, map[string]struct{}{"order": {}})
	if res.Created != 2 || res.Skipped != 2 || len(res.Failed) != 1 || len(create) != 2 || create[0].Name != "订单" || create[1].Name != "支付" {
		t.Fatalf("create %+v res %+v", create, res)
	}
}
