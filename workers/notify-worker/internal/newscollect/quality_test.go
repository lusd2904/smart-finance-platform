package newscollect

import "testing"

func TestSourceCredibilityAndNewsQuality(t *testing.T) {
	if SourceCredibility("SEC_EDGAR") != 1 || SourceCredibility("reuters") != 0.8 || SourceCredibility("jin10") != 0.65 || SourceCredibility("x_monitor") != 0.35 {
		t.Fatal("source weights do not match the shared tiers")
	}
	noisy := AssessNewsQuality("午评：指数涨跌一览，惊天反转", "沪指涨0.2%", "eastmoney")
	if noisy.Entropy <= 0 || noisy.ContentRatio <= 0 || !noisy.IsNoise || noisy.QualityFactor <= 0 || noisy.Reason == "" {
		t.Fatalf("expected noisy item assessment: %+v", noisy)
	}
	official := AssessNewsQuality("午评：公告一览", "公司签署重大合同并披露回购方案", "cninfo")
	if official.IsNoise {
		t.Fatalf("official disclosure should never be filtered as noise: %+v", official)
	}
	clean := AssessNewsQuality("公司签署重大合同", "公司公告称已完成重大项目签约。", "reuters")
	if clean.IsNoise || clean.QualityFactor <= noisy.QualityFactor {
		t.Fatalf("event report should outrank noisy ticker copy: %+v", clean)
	}
}
