package handlers

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lusd2904/smart-finance-platform/services/trade-exec"
)

func TestWriteTradeErr401004IsNotSessionJWT(t *testing.T) {
	rec := httptest.NewRecorder()
	writeTradeErr(rec, tradeexec.ClassifyBrokerError(errors.New("401004 access token invalid")))
	var body struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Code != 401004 {
		t.Fatalf("code=%d body=%s", body.Code, rec.Body.String())
	}
	if strings.Contains(body.Msg, "请重新登录") || strings.Contains(body.Msg, "用户token已失效") {
		t.Fatalf("must not look like JWT expiry: %s", body.Msg)
	}
	if !strings.Contains(body.Msg, "OpenAPI") {
		t.Fatalf("msg=%s", body.Msg)
	}
}

func TestWriteTradeErr401003ExpiredDistinct(t *testing.T) {
	rec := httptest.NewRecorder()
	writeTradeErr(rec, tradeexec.ClassifyBrokerError(errors.New("401003 token expired")))
	var body struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Code != 401003 {
		t.Fatalf("code=%d body=%s", body.Code, rec.Body.String())
	}
	if strings.Contains(body.Msg, "401004") {
		t.Fatalf("expired must not look like 401004: %s", body.Msg)
	}
}

func TestWriteTradeErrGenericSanitizedAt500(t *testing.T) {
	rec := httptest.NewRecorder()
	writeTradeErr(rec, errors.New("network timeout"))
	var body struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Code != 500 || body.Msg != "服务内部错误，请稍后重试" {
		t.Fatalf("expected sanitized 500 error, body=%+v", body)
	}
}
