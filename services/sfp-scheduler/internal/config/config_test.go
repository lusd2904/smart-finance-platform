package config

import "testing"

func TestLoadDefaultsTimezoneToUTC(t *testing.T) {
	t.Setenv("SCHEDULER_TZ", "")
	t.Setenv("TZ", "Asia/Shanghai")
	if DefaultTimezone != "UTC" {
		t.Fatalf("DefaultTimezone=%q want UTC", DefaultTimezone)
	}
	cfg := Load()
	if cfg.Timezone != "UTC" {
		t.Fatalf("Load().Timezone=%q want UTC when SCHEDULER_TZ unset", cfg.Timezone)
	}
	t.Setenv("SCHEDULER_TZ", "Asia/Shanghai")
	if got := Load().Timezone; got != "Asia/Shanghai" {
		t.Fatalf("explicit SCHEDULER_TZ=%q want Asia/Shanghai", got)
	}
}
