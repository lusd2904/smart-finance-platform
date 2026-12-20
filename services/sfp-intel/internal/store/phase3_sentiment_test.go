package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestToolSymbolNewsEventsPhase3ABSAAndEntityImpacts(t *testing.T) {
	t.Run("absa_enriched_and_unrevoked_entity_impacts", func(t *testing.T) {
		evTime := time.Date(2026, 12, 17, 10, 30, 0, 0, time.UTC)
		conn := &toolStubConnector{
			fn: func(query string, args []interface{}) (*toolStubRows, error) {
				switch {
				case strings.Contains(query, "FROM market_instrument"):
					return &toolStubRows{
						cols: []string{"name"},
						rows: [][]driver.Value{{"腾讯控股"}},
					}, nil
				case strings.Contains(query, "FROM algo_symbol_sentiment"):
					if !strings.Contains(query, "absa_score") {
						t.Fatalf("expected extended ABSA query, got %s", query)
					}
					return &toolStubRows{
						cols: []string{"d", "score", "cnt", "title", "absa", "surp", "nov", "prop", "div", "dom", "hr"},
						rows: [][]driver.Value{{"2026-12-17", 42.5, int64(8), "业绩超预期", 0.65, 1.4, 0.8, 0.25, 0.12, "earnings_beat", int64(1)}},
					}, nil
				case strings.Contains(query, "FROM algo_news_event"):
					return &toolStubRows{
						cols: []string{"day", "cnt", "ratio", "sample"},
						rows: [][]driver.Value{{"2026-12-17", int64(12), 2.8, "公告解读"}},
					}, nil
				case strings.Contains(query, "FROM sentiment_entity_impact"):
					if !strings.Contains(query, "COALESCE(revoked,0)=0") || !strings.Contains(query, "UPPER(IFNULL(market,''))") {
						t.Fatalf("expected revoked and market filters in entity impact query: %s", query)
					}
					if len(args) < 3 || args[1] != "HK" || args[2] != "HK" {
						t.Fatalf("expected HK market filter args, got %#v", args)
					}
					return &toolStubRows{
						cols: []string{"event_type", "summary", "sentiment", "surprise", "event_time", "high_risk"},
						rows: [][]driver.Value{{"regulatory_probe", "合规核查", -0.85, -1.7, evTime, int64(1)}},
					}, nil
				case strings.Contains(query, "FROM sentiment_news"):
					return &toolStubRows{
						cols: []string{"title", "source", "pub"},
						rows: [][]driver.Value{{"腾讯控股公告", "HKEX", "2026-12-17 10:00"}},
					}, nil
				default:
					return &toolStubRows{}, nil
				}
			},
		}
		db := sql.OpenDB(conn)
		defer db.Close()

		got := (&Store{db: db}).ToolSymbolNewsEvents(context.Background(), "0700.HK", "HK", 5)
		sent, ok := got["sentiment"].(map[string]interface{})
		if !ok || sent["absaScore"] != 0.65 || sent["dominantEvent"] != "earnings_beat" || sent["highRiskCount"] != int64(1) {
			t.Fatalf("unexpected enriched sentiment payload: %#v", got["sentiment"])
		}
		impacts, ok := got["entityImpacts"].([]map[string]interface{})
		if !ok || len(impacts) != 1 || impacts[0]["eventType"] != "regulatory_probe" || impacts[0]["highRisk"] != true {
			t.Fatalf("unexpected entityImpacts payload: %#v", got["entityImpacts"])
		}
	})

	t.Run("legacy_sentiment_schema_fallback", func(t *testing.T) {
		sentCalls := 0
		conn := &toolStubConnector{
			fn: func(query string, args []interface{}) (*toolStubRows, error) {
				if strings.Contains(query, "FROM algo_symbol_sentiment") {
					sentCalls++
					if strings.Contains(query, "absa_score") {
						return nil, errors.New("Error 1054 (42S22): Unknown column 'absa_score' in 'field list'")
					}
					return &toolStubRows{
						cols: []string{"d", "score", "cnt", "title"},
						rows: [][]driver.Value{{"2026-12-17", 18.0, int64(3), "基础情绪标题"}},
					}, nil
				}
				return &toolStubRows{}, nil
			},
		}
		db := sql.OpenDB(conn)
		defer db.Close()

		got := (&Store{db: db}).LoadSymbolOneshotContext(context.Background(), "AAPL", "US")
		sent, ok := got["symbolSentiment"].(map[string]interface{})
		if !ok || sent["score"] != 18.0 || sent["lastTitle"] != "基础情绪标题" {
			t.Fatalf("expected legacy fallback sentiment in oneshot context, got %#v (calls=%d)", got["symbolSentiment"], sentCalls)
		}
	})
}

func TestOpenSymbolsMarketIsolation(t *testing.T) {
	ut := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	conn := &toolStubConnector{
		fn: func(query string, args []interface{}) (*toolStubRows, error) {
			if strings.Contains(query, "SELECT DATE_FORMAT(MAX(as_of)") {
				return &toolStubRows{
					cols: []string{"as_of"},
					rows: [][]driver.Value{{"2026-12-17"}},
				}, nil
			}
			if strings.Contains(query, "FROM algo_symbol_sentiment") {
				if !strings.Contains(query, "UPPER(s.market)=?") && !strings.Contains(query, "UPPER(market)=?") {
					t.Fatalf("expected explicit market predicate in OpenSymbols query: %s", query)
				}
				return &toolStubRows{
					cols: []string{"symbol", "market", "name", "score", "news_count", "last_title", "as_of", "update_time"},
					rows: [][]driver.Value{{"00700.HK", "HK", "腾讯控股", 55.2, int64(9), "港股业绩快报", "2026-12-17", ut}},
				}, nil
			}
			return &toolStubRows{}, nil
		},
	}
	db := sql.OpenDB(conn)
	defer db.Close()

	items, asOf, err := (&Store{db: db}).OpenSymbols(context.Background(), []string{"00700.HK"}, "hk", 10)
	if err != nil {
		t.Fatalf("OpenSymbols returned err: %v", err)
	}
	if asOf != "2026-12-17" || len(items) != 1 || items[0].Market != "HK" || items[0].Symbol != "00700.HK" {
		t.Fatalf("unexpected OpenSymbols result: asOf=%q items=%#v", asOf, items)
	}

	topItems, topAsOf, err := (&Store{db: db}).OpenSymbols(context.Background(), nil, "HK", 5)
	if err != nil {
		t.Fatalf("OpenSymbols market top returned err: %v", err)
	}
	if topAsOf != "2026-12-17" || len(topItems) != 1 || topItems[0].UpdatedAt == "" {
		t.Fatalf("unexpected top OpenSymbols result: asOf=%q items=%#v", topAsOf, topItems)
	}
}
