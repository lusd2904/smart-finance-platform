package llm

import (
	"bufio"
	"encoding/base64"
	"os"
	"strings"
	"testing"
)

func TestRepairRealFailures(t *testing.T) {
	f, err := os.Open(os.Getenv("FAILED_RAW"))
	if err != nil {
		t.Skip("no FAILED_RAW")
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<22)
	ok, bad := 0, 0
	for sc.Scan() {
		parts := strings.SplitN(sc.Text(), "\t", 2)
		raw, _ := base64.StdEncoding.DecodeString(strings.ReplaceAll(parts[1], "\\n", ""))
		r, err := parseJSON(string(raw))
		if err == nil && r.Summary != "" && r.A.Direction != "" {
			ok++
		} else {
			bad++
			if bad < 6 {
				t.Logf("id %s err %v tail %q", parts[0], err, string(raw)[max(0, len(raw)-200):])
			}
		}
	}
	t.Logf("repaired %d / %d", ok, ok+bad)
}
