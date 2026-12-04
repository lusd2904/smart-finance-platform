package tradeexec

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"math"
	"strings"
	"testing"

	"github.com/fernet/fernet-go"
	"github.com/longbridge/openapi-go/trade"
)

func TestMapSDKOrderUsesBrokerRemark(t *testing.T) {
	o := &trade.Order{
		OrderId: "ORD-1",
		Symbol:  "AAPL.US",
		Remark:  "cid_abc_123",
		Msg:     "",
	}
	mapped := mapSDKOrder(o)
	if mapped.Remark != "cid_abc_123" {
		t.Fatalf("expected Remark=cid_abc_123, got %q (Msg=%q)", mapped.Remark, mapped.Msg)
	}
}

func TestOpenSellQuantityMatchesHKLeadingZerosAndExcludesCancelledWaitToCancel(t *testing.T) {
	orders := []Order{
		{Symbol: "700.HK", Side: "Sell", Status: "SubmittedStatus", Quantity: 200, ExecutedQuantity: 100},
		{Symbol: "00700.HK", Side: "Sell", Status: "WaitToCancelStatus", Quantity: 100},
		{Symbol: "700.US", Side: "Sell", Status: "SubmittedStatus", Quantity: 999},
	}
	got := OpenSellQuantity(orders, "00700", "HK")
	if got != 200 {
		t.Fatalf("OpenSellQuantity(00700, HK) = %v, want 200", got)
	}
	if IsCancelledLikeStatus("WaitToCancelStatus") {
		t.Fatal("WaitToCancelStatus is open, must not be cancelled-like")
	}
	if IsCancelledLikeStatus("PendingReplaceStatus") || IsCancelledLikeStatus("ReplacedStatus") {
		t.Fatal("PendingReplace / Replaced must not be cancelled-like")
	}
}

func TestSellableQuantityDoesNotFallbackToLockedQuantity(t *testing.T) {
	pos := Position{Symbol: "AAPL.US", Quantity: 10, AvailableQuantity: 0}
	if got := SellableQuantity(&pos); got != 0 {
		t.Fatalf("SellableQuantity must be 0 when AvailableQuantity=0, got %v", got)
	}
	if got := PositionQuantity(&pos); got != 10 {
		t.Fatalf("PositionQuantity must reflect total held 10, got %v", got)
	}
	acc := Account{Configured: true}
	eval := EvaluateManualOrder(acc, []Position{pos}, nil, ManualEvalInput{
		Symbol: "AAPL", Side: "sell", Quantity: 1, Market: "US", Fx: NewFxRates(),
	}, 100)
	if eval.OK {
		t.Fatalf("manual sell with AvailableQuantity=0 must be blocked: %+v", eval)
	}
}

func TestPickAvailableCashZeroDoesNotFallbackToTotalCash(t *testing.T) {
	acc := Account{
		Configured: true,
		Balances: []Balance{{
			Currency:      "USD",
			TotalCash:     10000,
			AvailableCash: 0,
			NetAssets:     10000,
		}},
	}
	if cash := PickAvailableCash(acc, NewFxRates()); cash != 0 {
		t.Fatalf("PickAvailableCash with 0 available cash must return 0, got %v", cash)
	}
}

func TestTotalPositionMarketValueMatchesBareLastPriceKeys(t *testing.T) {
	positions := []Position{
		{Symbol: "AAPL.US", Quantity: 10, AvailableQuantity: 10, CostPrice: 100},
		{Symbol: "700.HK", Quantity: 100, AvailableQuantity: 100, CostPrice: 300, Currency: "HKD"},
	}
	lastPrices := map[string]float64{
		"AAPL":  200,
		"00700": 390,
	}
	fx := FxRates{USDHKD: 7.8, USDCNY: 7.2}
	mv := TotalPositionMarketValue(positions, &fx, lastPrices)
	// 10*200 = 2000 USD; 100*390/7.8 = 5000 USD => 7000 USD
	if math.Abs(mv-7000) > 0.05 {
		t.Fatalf("TotalPositionMarketValue = %v, want 7000", mv)
	}
}

func TestCredsSignatureHashesSecretsAndIncludesPaper(t *testing.T) {
	c1 := Creds{UserID: 1, AppKey: "ak", AppSecret: "super-secret", AccessToken: "tok", Region: "cn", Paper: false}
	c2 := Creds{UserID: 1, AppKey: "ak", AppSecret: "super-secret", AccessToken: "tok", Region: "cn", Paper: true}
	sig1, sig2 := c1.Signature(), c2.Signature()
	if strings.Contains(sig1, "super-secret") || strings.Contains(sig1, "tok") {
		t.Fatalf("Signature leaked raw secret: %q", sig1)
	}
	if sig1 == sig2 {
		t.Fatal("Signature must distinguish Paper=true vs Paper=false")
	}
}

func TestRoundLimitPriceAndFXSafety(t *testing.T) {
	if got := RoundLimitPrice(math.NaN(), "US"); got != 0 {
		t.Fatalf("NaN RoundLimitPrice = %v, want 0", got)
	}
	if got := RoundLimitPrice(0.00001, "US"); got != 0 {
		t.Fatalf("sub-tick RoundLimitPrice = %v, want 0", got)
	}
	fx := NewFxRates()
	if usd := fx.ToUSD(780, "HK"); math.Abs(usd-100) > 1e-6 {
		t.Fatalf("ToUSD(780, HK) = %v, want 100", usd)
	}
	if hkd := (FxRates{}).FromUSD(100, "HKD"); math.Abs(hkd-780) > 1e-6 {
		t.Fatalf("zero FxRates FromUSD = %v, want fallback 780", hkd)
	}
}

func TestDecryptCredentialSupportsJSONKeyring(t *testing.T) {
	sum := sha256.Sum256([]byte("json-k2-secret"))
	k := fernet.MustDecodeKeys(base64.URLEncoding.EncodeToString(sum[:]))
	tok, err := fernet.EncryptAndSign([]byte("broker-val"), k[0])
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CREDENTIAL_ENCRYPTION_KEYRING", `{"k1":"old","k2":"json-k2-secret"}`)
	if got := DecryptOrRaw("v2:k2:"+string(tok), "", "", "prod"); got != "broker-val" {
		t.Fatalf("JSON keyring decrypt got %q", got)
	}
}

func TestSubmitOrderWithoutHaltCheckFailsClosed(t *testing.T) {
	b := NewSDKBroker()
	res := b.SubmitOrder(context.Background(), Creds{UserID: 1, AppKey: "k", AppSecret: "s", AccessToken: "t"}, SubmitReq{
		Symbol: "AAPL", Side: "buy", Quantity: 1, OrderType: "LO", Price: 100, Market: "US",
	})
	if res.OK || !strings.Contains(res.Message, "Fail-Closed") {
		t.Fatalf("SubmitOrder without HaltCheck must fail closed: %+v", res)
	}
}
