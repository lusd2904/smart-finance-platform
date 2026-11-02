package jobs

import "testing"

func TestNewsDedupKey(t *testing.T) {
	a := newsDedupKey("【财联社】美联储宣布维持利率不变，符合市场预期")
	b := newsDedupKey("美联储宣布维持利率不变, 符合市场预期!")
	if a == "" || a != b {
		t.Fatalf("%q vs %q", a, b)
	}
	if newsDedupKey("短") != "" {
		t.Fatal("short title should not dedup")
	}
}

func TestPickTiering(t *testing.T) {
	var rows []map[string]interface{}
	for i := 0; i < 10; i++ {
		rows = append(rows, map[string]interface{}{"pickScore": float64(i), "recommendation": "关注"})
	}
	rows[3]["recommendation"] = "回避"
	applyPickTiering(rows)
	if rows[9]["recommendation"] != "买入" || rows[0]["recommendation"] != "观望" || rows[3]["recommendation"] != "回避" || rows[5]["recommendation"] != "关注" {
		t.Fatalf("%v", rows)
	}
}
