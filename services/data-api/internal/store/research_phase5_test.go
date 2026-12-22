package store

import "testing"

func TestAttachResearchFinancialQualityAcceptsBothJSONKeys(t *testing.T) {
	raw := "{\"quality\":{\"piotroskiFScore\":7,\"accruals\":0.12,\"ocfToNi\":0.8}}"
	for _, key := range []string{"rawJson", "raw_json"} {
		row := map[string]interface{}{key: raw}
		attachResearchFinancialQuality(row)
		if row["rawJsonValid"] != true || row["rawJsonBytes"] != len(raw) || row["piotroskiFScore"] != float64(7) || row["fScore"] != float64(7) || row["accruals"] != 0.12 || row["ocfToNi"] != 0.8 {
			t.Errorf("quality metadata was not exposed for %s: %#v", key, row)
		}
		if _, ok := row["rawJson"]; ok {
			t.Errorf("raw JSON leaked through rawJson: %#v", row)
		}
		if _, ok := row["raw_json"]; ok {
			t.Errorf("raw JSON leaked through raw_json: %#v", row)
		}
	}
}
