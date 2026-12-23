package config

import (
	"strings"
	"testing"
)

func TestLoadDoesNotRequireInfluxToken(t *testing.T) {
	t.Setenv("JWT_SECRET_KEY", "test-secret")
	t.Setenv("DB_PASSWORD", "test-pass")
	t.Setenv("INFLUX_TOKEN", "")
	t.Setenv("WS_ALLOWED_ORIGINS", "https://portal.example.com, app.example.com")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() should succeed without INFLUX_TOKEN, got err=%v", err)
	}
	if len(cfg.WSAllowedOrigins) != 2 || cfg.WSAllowedOrigins[0] != "https://portal.example.com" || cfg.WSAllowedOrigins[1] != "app.example.com" {
		t.Fatalf("unexpected WSAllowedOrigins: %#v", cfg.WSAllowedOrigins)
	}
	if !strings.Contains(cfg.MySQLDSN(), "loc=UTC") {
		t.Fatalf("MySQLDSN missing loc=UTC: %s", cfg.MySQLDSN())
	}
	if strings.Contains(cfg.MySQLDSN(), "Asia") {
		t.Fatalf("MySQLDSN must not use non-UTC loc: %s", cfg.MySQLDSN())
	}
}
