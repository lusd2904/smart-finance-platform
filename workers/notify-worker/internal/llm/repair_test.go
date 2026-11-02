package llm

import "testing"

func TestRepairMissingBracesAndQuotes(t *testing.T) {
	cases := []string{
		`{"summary":"s","us":{"direction":"利多","score":1,"reason":"r","hk":{"direction":"中性","score":0,"reason":"r","a":{"direction":"利空","score":-2,"reason":"r","risk_events":"x"}`,
		`{"summary":"关注"十五五"规划","us":{"direction":"利多","score":1,"reason":"r"},"hk":{"direction":"中性","score":0,"reason":"r"},"a":{"direction":"利空","score":-2,"reason":"r"},"risk_events":"x",}`,
		`{"summary":"s","us":{"direction":"利多","score":1,"reason":"r"},"hk":{"direction":"中性","score":0,"reason":"r"},"a":{"direction":"利空","score":-2,"reason":"r","risk_events":"x"}`,
	}
	for i, c := range cases {
		r, err := parseJSON(c)
		if err != nil {
			t.Fatalf("case %d: %v (%s)", i, err, RepairJSON(c))
		}
		if r.A.Direction != "利空" || r.RiskEvents != "x" || r.US.Direction != "利多" {
			t.Fatalf("case %d: bad result %+v", i, r)
		}
	}
}

func TestTruncateRunes(t *testing.T) {
	if got := TruncateRunes("中文字符串", 2); got != "中文" {
		t.Fatal(got)
	}
}
