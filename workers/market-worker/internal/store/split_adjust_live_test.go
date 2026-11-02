package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"strings"
	"testing"

	_ "github.com/go-sql-driver/mysql"
)

// go test -run TestSplitAdjustLive ; requires SPLIT_DSN (never committed / printed)
func TestSplitAdjustLive(t *testing.T) {
	dsn := os.Getenv("SPLIT_DSN")
	if dsn == "" {
		t.Skip("no SPLIT_DSN")
	}
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal(err)
	}
	s := &Service{db: db}
	p := map[string]any{"dryRun": os.Getenv("SPLIT_APPLY") != "1"}
	if v := os.Getenv("SPLIT_SYMS"); v != "" {
		var l []any
		for _, x := range strings.Split(v, ",") {
			l = append(l, x)
		}
		p["symbols"] = l
	}
	out, err := s.SplitAdjust(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.MarshalIndent(out, "", " ")
	t.Log(string(b))
}

func TestCleanRatio(t *testing.T) {
	for r, want := range map[float64]bool{4: true, 0.1: true, 1.5: true, 0.025: true, 6.665: false, 2.39: false, 1.358: false, 1 / 7.7: false, 2.2: true, 1 / 3.33: false} {
		if cleanRatio(r) != want {
			t.Errorf("%v want %v", r, want)
		}
	}
}
