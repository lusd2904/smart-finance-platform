package store

import "testing"

func TestAttachPickFactorMetadataKeepsPhase5Fields(t *testing.T) {
	item := map[string]interface{}{}
	attachPickFactorMetadata(item, "{\"mlUncertainty\":0.4,\"mlCiLow\":-1,\"mlCiHigh\":2,\"predUncertainty\":0.5,\"predCiLow\":-2,\"predCiHigh\":3,\"piotroskiFScore\":8,\"accruals\":0.2,\"smartMoneyScore\":0.7,\"microScore\":0.8,\"filingDiff\":{\"textChangeScore\":0.4},\"filingRiskToneDelta\":-0.3,\"macroDefenseActive\":true,\"falsificationTriggers\":[\"x\"]}")
	ml := item["ml"].(map[string]interface{})
	for _, key := range []string{"mlUncertainty", "mlCiLow", "mlCiHigh", "predUncertainty", "predCiLow", "predCiHigh"} {
		if _, ok := ml[key]; !ok {
			t.Errorf("missing ml.%s: %#v", key, ml)
		}
	}
	for _, key := range []string{"piotroskiFScore", "accruals", "smartMoneyScore", "microScore", "filingDiff", "filingRiskToneDelta", "macroDefenseActive", "falsificationTriggers"} {
		if _, ok := item[key]; !ok {
			t.Errorf("missing top-level %s: %#v", key, item)
		}
	}
}
