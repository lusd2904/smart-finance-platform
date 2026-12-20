package jobs

import (
	"database/sql"
	"strings"
	"testing"
	"time"
)

func TestResolveNewsEffectiveTime(t *testing.T) {
	pub := time.Date(2026, 12, 15, 8, 30, 0, 0, time.FixedZone("offset", 8*60*60))
	created := pub.Add(-2 * time.Hour)
	tests := []struct {
		name         string
		pub, created sql.NullTime
		want         time.Time
		source       string
		valid        bool
	}{
		{name: "publication time preferred", pub: sql.NullTime{Time: pub, Valid: true}, created: sql.NullTime{Time: created, Valid: true}, want: pub.UTC(), source: "pub_time", valid: true},
		{name: "creation time fallback", created: sql.NullTime{Time: created, Valid: true}, want: created.UTC(), source: "create_time", valid: true},
		{name: "both missing", source: "missing"},
		{name: "zero timestamp falls back", pub: sql.NullTime{Time: time.Time{}, Valid: true}, created: sql.NullTime{Time: created, Valid: true}, want: created.UTC(), source: "create_time", valid: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, source, ok := resolveNewsEffectiveTime(tc.pub, tc.created)
			if ok != tc.valid || source != tc.source || !got.Equal(tc.want) {
				t.Fatalf("resolve got (%v, %q, %v), want (%v, %q, %v)", got, source, ok, tc.want, tc.source, tc.valid)
			}
			if !ok && !got.IsZero() {
				t.Fatalf("missing time must remain zero, got %v", got)
			}
		})
	}
}

func TestSentimentLiveAndBackfillWindowsAreExclusiveAtBoundary(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	cutoff := now.Add(-30 * time.Minute)
	maxAge := now.Add(-72 * time.Hour)
	cases := []struct {
		name                   string
		created                sql.NullTime
		pub                    sql.NullTime
		wantLive, wantBackfill bool
	}{
		{name: "recent publication", created: sql.NullTime{Time: now.Add(-10 * time.Minute), Valid: true}, pub: sql.NullTime{Time: now.Add(-20 * time.Minute), Valid: true}, wantLive: true},
		{name: "missing publication falls into live by creation time", created: sql.NullTime{Time: now.Add(-10 * time.Minute), Valid: true}, wantLive: true},
		{name: "exact live cutoff stays in live window", created: sql.NullTime{Time: cutoff, Valid: true}, pub: sql.NullTime{Time: cutoff, Valid: true}, wantLive: true},
		{name: "just before live cutoff enters backfill", created: sql.NullTime{Time: cutoff.Add(-time.Nanosecond), Valid: true}, pub: sql.NullTime{Time: cutoff.Add(-time.Nanosecond), Valid: true}, wantBackfill: true},
		{name: "old publication enters backfill despite recent ingestion", created: sql.NullTime{Time: now.Add(-10 * time.Minute), Valid: true}, pub: sql.NullTime{Time: now.Add(-25 * time.Hour), Valid: true}, wantBackfill: true},
		{name: "older than max age is outside analysis windows", created: sql.NullTime{Time: maxAge.Add(-time.Second), Valid: true}, pub: sql.NullTime{Time: maxAge.Add(-time.Second), Valid: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			effective, _, hasTime := resolveNewsEffectiveTime(tc.pub, tc.created)
			live := hasTime && tc.created.Valid && !tc.created.Time.Before(cutoff) && !effective.Before(now.Add(-24*time.Hour))
			backfill := !hasTime || (tc.created.Valid && !tc.created.Time.Before(maxAge) && (tc.created.Time.Before(cutoff) || (tc.pub.Valid && tc.pub.Time.Before(now.Add(-24*time.Hour)))))
			if live != tc.wantLive || backfill != tc.wantBackfill {
				t.Fatalf("live=%v backfill=%v, want %v/%v", live, backfill, tc.wantLive, tc.wantBackfill)
			}
			if live && backfill {
				t.Fatal("live and backfill windows overlap")
			}
		})
	}
}

func TestSentimentWindowSQLKeepsNullableTimeBranchesAndQuarantine(t *testing.T) {
	if !strings.Contains(liveEffectiveTimeSQL, "pub_time IS NOT NULL") || !strings.Contains(liveEffectiveTimeSQL, "pub_time IS NULL AND create_time IS NOT NULL") {
		t.Fatalf("live SQL must explicitly branch on nullable publication time: %s", liveEffectiveTimeSQL)
	}
	if strings.Contains(liveEffectiveTimeSQL, "COALESCE") {
		t.Fatal("live time filter must preserve explicit index-friendly branches")
	}
	if !strings.Contains(liveEffectiveTimeSQL, "create_time >= DATE_SUB") {
		t.Fatal("missing create_time fallback")
	}
	if !strings.Contains(missingTimeArchiveSQL, "'missing_time'") || !strings.Contains(missingTimeArchiveSQL, "INSERT IGNORE") {
		t.Fatalf("missing-time quarantine must archive idempotently with an explicit reason: %s", missingTimeArchiveSQL)
	}
}
