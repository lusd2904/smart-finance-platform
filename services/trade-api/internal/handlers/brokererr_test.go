package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/auth"
	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/repo"
	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/service"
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

type expiredOrdersRepo struct{}

func (expiredOrdersRepo) LoadCreds(context.Context, int) (tradeexec.Creds, error) {
	return tradeexec.Creds{AppKey: "k", AppSecret: "s", AccessToken: "t"}, nil
}
func (expiredOrdersRepo) ListPositionExitStates(context.Context, int) ([]repo.PositionExitState, error) {
	return nil, nil
}
func (expiredOrdersRepo) LoadSettings(context.Context, int) (tradeexec.UserSettings, error) {
	return tradeexec.UserSettings{}, nil
}
func (expiredOrdersRepo) SaveAutoSettings(context.Context, int, bool, float64, float64) error {
	return nil
}
func (expiredOrdersRepo) CreatePendingOrderIntent(context.Context, string, int, string, string, string, string, float64, float64, string) error {
	return nil
}
func (expiredOrdersRepo) UpdateOrderIntent(context.Context, string, int, string, string, string) error {
	return nil
}

type expiredOrdersBroker struct{}

func (expiredOrdersBroker) AccountBalance(context.Context, tradeexec.Creds) (tradeexec.Account, error) {
	return tradeexec.Account{}, nil
}
func (expiredOrdersBroker) Positions(context.Context, tradeexec.Creds) ([]tradeexec.Position, error) {
	return nil, nil
}
func (expiredOrdersBroker) TodayOrders(context.Context, tradeexec.Creds) ([]tradeexec.Order, error) {
	return nil, errors.New("401003 token expired")
}
func (expiredOrdersBroker) HistoryOrders(context.Context, tradeexec.Creds, int) ([]tradeexec.Order, error) {
	return nil, errors.New("401003 token expired")
}
func (expiredOrdersBroker) FindOrder(context.Context, tradeexec.Creds, string) (tradeexec.Order, string, bool, error) {
	return tradeexec.Order{}, "", false, errors.New("401003 token expired")
}
func (expiredOrdersBroker) CancelOrder(context.Context, tradeexec.Creds, string) (bool, string) {
	return false, "401003 token expired"
}
func (expiredOrdersBroker) RealtimeQuotes(context.Context, tradeexec.Creds, []string, string) ([]tradeexec.Quote, error) {
	return nil, errors.New("401003 token expired")
}
func (expiredOrdersBroker) SubmitOrder(context.Context, tradeexec.Creds, tradeexec.SubmitReq) tradeexec.SubmitResult {
	return tradeexec.SubmitResult{}
}

func TestServerOrdersReturns401003OnExpiredToken(t *testing.T) {
	srv := &Server{
		Trade: &service.Trade{
			Broker: expiredOrdersBroker{},
			Repo:   expiredOrdersRepo{},
		},
	}
	req := httptest.NewRequest(http.MethodGet, "/trade/orders?scope=today", nil)
	req = req.WithContext(auth.WithUser(req.Context(), &auth.User{UserID: 101}))
	rec := httptest.NewRecorder()
	srv.Orders(rec, req)
	var body struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Code != 401003 {
		t.Fatalf("expected 401003 from Server.Orders, got code=%d body=%s", body.Code, rec.Body.String())
	}
}
