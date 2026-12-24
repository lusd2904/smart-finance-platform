package handlers

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestConfigByKeyBlocksSensitiveKeys(t *testing.T) {
	srv := &Server{}
	for _, key := range []string{
		"sys.user.initPassword",
		"SYS.USER.INITPASSWORD",
		"trade.api.secret",
		"longbridge.access.token",
		"webhook_apikey",
	} {
		req := httptest.NewRequest(http.MethodGet, "/system/config/configKey/"+key, nil)
		rec := httptest.NewRecorder()
		srv.ConfigByKey(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for sensitive key %q, got %d body=%s", key, rec.Code, rec.Body.String())
		}
	}
}
