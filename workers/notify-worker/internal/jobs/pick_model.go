package jobs

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"
	"time"

	factor "github.com/lusd2904/smart-finance-platform/services/quantfactor"
)

// PickModel is the active pick_weights version for a market (self-learning loop, phase 1).
type PickModel struct {
	ID          int64              `json:"id"`
	Version     int                `json:"version"`
	Preset      string             `json:"preset"`
	Weights     map[string]float64 `json:"weights"`
	ScoringRule string             `json:"scoringRule"`
	ScoringMode string             `json:"scoringMode,omitempty"`
	Source      string             `json:"source"` // table | fallback
}

var (
	pickModelMu    sync.Mutex
	pickModelCache = map[string]pickModelEntry{}
)

type pickModelEntry struct {
	m  PickModel
	at time.Time
}

const pickModelTTL = 60 * time.Second

// fallbackPickModel mirrors the 2026-11-02 live config when the table is empty/unreadable.
func fallbackPickModel(mkt string) PickModel {
	rule := "item2"
	mode := factor.ModeCSNeutralV1
	if mkt == "US" {
		rule = "legacy"
	}
	return PickModel{Weights: factor.MarketWeights(mkt), ScoringRule: rule, ScoringMode: mode, Source: "fallback", Preset: "code"}
}

func (s *Service) activePickModel(ctx context.Context, mkt string) PickModel {
	pickModelMu.Lock()
	if e, ok := pickModelCache[mkt]; ok && time.Since(e.at) < pickModelTTL {
		pickModelMu.Unlock()
		return e.m
	}
	pickModelMu.Unlock()
	m, err := s.loadActiveModel(ctx, "pick_weights", mkt)
	if err != nil {
		slog.Warn("pick model fallback", "market", mkt, "err", err)
		m = fallbackPickModel(mkt)
	}
	slog.Info("pick model loaded", "market", mkt, "source", m.Source, "version", m.Version, "preset", m.Preset, "rule", m.ScoringRule)
	pickModelMu.Lock()
	pickModelCache[mkt] = pickModelEntry{m, time.Now()}
	pickModelMu.Unlock()
	return m
}

func (s *Service) loadActiveModel(ctx context.Context, learner, mkt string) (PickModel, error) {
	var m PickModel
	var raw []byte
	err := s.db.QueryRowContext(ctx, `SELECT id, version, params FROM algo_model_versions
WHERE learner=? AND market=? AND active=1 ORDER BY id DESC LIMIT 1`, learner, mkt).Scan(&m.ID, &m.Version, &raw)
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return m, err
	}
	if m.ScoringRule != "legacy" {
		m.ScoringRule = "item2"
	}
	if m.ScoringMode == "" {
		m.ScoringMode = factor.ModeCSNeutralV1
	}
	if len(m.Weights) == 0 {
		m.Weights = nil
	} else {
		if pickP4HasMultiSourceWeights(m.Weights) {
			m.Weights = factor.NormalizeAllWeights(m.Weights)
		} else {
			m.Weights = factor.NormalizeWeights(m.Weights)
		}
	}
	m.Source = "table"
	return m, nil
}

func copyWeights(w map[string]float64) map[string]float64 {
	if w == nil {
		return nil
	}
	o := make(map[string]float64, len(w))
	for k, v := range w {
		o[k] = v
	}
	return o
}
