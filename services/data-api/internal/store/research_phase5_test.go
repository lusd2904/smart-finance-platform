package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"strings"
	"testing"
)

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

func TestResearchListPageSizeMatchesPaginateCap200(t *testing.T) {
	var sawLimit int64
	db := sql.OpenDB(streakConnector{query: func(q string, args []driver.NamedValue) (driver.Rows, error) {
		switch {
		case strings.Contains(q, "SELECT COUNT(*)"):
			return &streakRows{count: 1, rows: [][]driver.Value{{int64(500)}}}, nil
		case strings.Contains(q, "SELECT p.batch_id"):
			return &streakRows{count: 1}, nil
		default:
			if len(args) >= 2 {
				sawLimit, _ = args[len(args)-2].Value.(int64)
			}
			return &streakRows{count: 1}, nil
		}
	}})
	defer db.Close()
	page, err := (&DB{sql: db}).ResearchList(context.Background(), ResearchQuery{BatchID: 1, PageNum: 1, PageSize: 500})
	if err != nil {
		t.Fatal(err)
	}
	if sawLimit != 200 || page.PageSize != 200 || !page.HasNext {
		t.Fatalf("expected SQL LIMIT=200 and PageSize=200, got limit=%d page=%+v", sawLimit, page)
	}
}
