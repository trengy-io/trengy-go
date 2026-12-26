package trengy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

var bg = context.Background()

type logs struct {
	mu     sync.Mutex
	events []LogEvent
}

func (l *logs) add(e LogEvent) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, e)
}

func (l *logs) all() []LogEvent {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]LogEvent(nil), l.events...)
}

func newClient(t *testing.T, f *fakeServer, extra ...Option) (*Client, *logs) {
	t.Helper()
	l := &logs{}
	options := append([]Option{WithAPIKey(testKey), WithBaseURL(f.URL), WithTimeout(2 * time.Second), WithLogger(l.add)}, extra...)
	c, err := New(options...)
	if err != nil {
		t.Fatal(err)
	}
	return c, l
}

func order(cid string) CreateOrderRequest {
	return CreateOrderRequest{ReceiveAddress: address, ResourceValue: 65000, ClientOrderID: cid}
}

func batch(cid string) CreateOrdersRequest {
	return CreateOrdersRequest{ClientOrderID: cid, Items: []BatchItem{{ReceiveAddress: address, Transfers: 1}, {ReceiveAddress: address, Transfers: 1}}}
}

func fast(timeout time.Duration) *WaitOptions {
	return &WaitOptions{Timeout: timeout, PollInterval: 10 * time.Millisecond}
}

func as[T error](t *testing.T, err error) T {
	t.Helper()
	var target T
	if !errors.As(err, &target) {
		t.Fatalf("want %T, got %T: %v", target, err, err)
	}
	return target
}

func unknown(t *testing.T, err error, status int) *PurchaseOutcomeUnknownError {
	t.Helper()
	e := as[*PurchaseOutcomeUnknownError](t, err)
	if e.Status != status {
		t.Fatalf("status %d, want %d: %v", e.Status, status, e)
	}
	if !strings.Contains(e.Error(), "outcome is unknown") {
		t.Fatal(e)
	}
	return e
}

func eq[T comparable](t *testing.T, got, want T) {
	t.Helper()
	if got != want {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestBuyAndWaitSuccess(t *testing.T) {
	f := newFake(t)
	c, _ := newClient(t, f)
	result, err := c.BuyAndWait(bg, order("order-1"), fast(5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	eq(t, result.Status(), "ResourcesDelegated")
	eq(t, *result.Order.ClientOrderID, "order-1")
	eq(t, result.Order.Raw["someFutureField"].(string), "ignored by clients")
	eq(t, f.chargeCount(), 1)
	post := f.posts("/energy/order")[0]
	eq(t, post.Body, `{"receiveAddress":"`+address+`","resourceValue":65000,"rentDurationInHours":1,"clientOrderId":"order-1"}`)
	eq(t, post.Headers["x-api-key"], testKey)
}

func TestRefundedIsReturned(t *testing.T) {
	f := newFake(t)
	f.set(func(f *fakeServer) { f.statusSequence = []string{"Created", "Refunded"} })
	c, _ := newClient(t, f)
	result, err := c.BuyAndWait(bg, order("order-1"), fast(5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	eq(t, result.Status(), "Refunded")
}

func TestWaitTimeoutCarriesOrderNumber(t *testing.T) {
	f := newFake(t)
	f.set(func(f *fakeServer) { f.statusSequence = []string{"Created", "Pending"} })
	c, _ := newClient(t, f)
	_, err := c.BuyAndWait(bg, order("slow-1"), &WaitOptions{Timeout: 200 * time.Millisecond, PollInterval: 20 * time.Millisecond})
	e := as[*WaitTimeoutError](t, err)
	eq(t, e.OrderID, 1000)
	eq(t, e.ClientOrderID, "slow-1")
	eq(t, e.LastStatus, "Pending")
	if !strings.Contains(e.Error(), "Order 1000 was accepted") || !strings.Contains(e.Error(), `not "not bought"`) {
		t.Fatal(e)
	}
	if !errors.Is(err, ErrTrengy) {
		t.Fatal("not ErrTrengy")
	}
	eq(t, f.chargeCount(), 1)
}

func TestDropAfterAcceptedPurchaseNoSecondCharge(t *testing.T) {
	f := newFake(t)
	c, l := newClient(t, f)
	f.addPlan(step{Method: "POST", Path: "/energy/order", DropAfterAccept: true})
	accepted, err := c.CreateOrder(bg, order("drop-1"))
	if err != nil {
		t.Fatal(err)
	}
	eq(t, accepted.ID, 1000)
	eq(t, f.chargeCount(), 1)
	posts := f.posts("/energy/order")
	eq(t, len(posts), 2)
	eq(t, posts[0].Body, posts[1].Body)
	found := false
	for _, e := range l.all() {
		found = found || e.Event == "connection_error"
	}
	if !found {
		t.Fatal("no connection_error event")
	}
}

func TestDropEveryAttemptNamesClientOrderID(t *testing.T) {
	f := newFake(t)
	c, _ := newClient(t, f, WithMaxRetryDelay(20*time.Millisecond))
	for i := 0; i < 3; i++ {
		f.addPlan(step{Method: "POST", Path: "/energy/order", Drop: true})
	}
	_, err := c.CreateOrder(bg, order("drop-2"))
	e := unknown(t, err, 0)
	eq(t, e.ClientOrderID, "drop-2")
	if !strings.Contains(e.Error(), "same ClientOrderID and the same parameters") {
		t.Fatal(e)
	}
	eq(t, len(f.posts("/energy/order")), 3)
	for i := 0; i < 3; i++ {
		f.addPlan(step{Method: "GET", Path: "/account/balance", Drop: true})
	}
	_, err = c.GetBalance(bg)
	as[*APIConnectionError](t, err)
}

func TestErrorsByStatus(t *testing.T) {
	f := newFake(t)
	c, _ := newClient(t, f)
	f.set(func(f *fakeServer) { f.balanceSun = 0 })
	_, err := c.CreateOrder(bg, order("o-1"))
	bad := as[*BadRequestError](t, err)
	eq(t, bad.Status, 400)
	eq(t, bad.Code, "insufficient_balance")
	eq(t, bad.RequestID, "req-1")
	api := as[*APIError](t, err)
	eq(t, api.Code, "insufficient_balance")
	f.set(func(f *fakeServer) { f.balanceSun = 100_000_000 })

	f.addPlan(step{Method: "POST", Path: "/energy/order", Status: 400,
		JSON:    map[string]any{"title": "One or more validation errors occurred.", "status": 400, "errors": map[string]any{"resourceValue": []any{"bad"}}},
		Headers: map[string]*string{"Content-Type": str("application/problem+json")}})
	_, err = c.CreateOrder(bg, order("o-2"))
	bad = as[*BadRequestError](t, err)
	eq(t, bad.Code, "")
	eq(t, fmt.Sprint(bad.Details["errors"]), "map[resourceValue:[bad]]")

	f.addPlan(step{Method: "GET", Path: "/energy/order/*", Status: 400, Text: str("Invalid deposit hash")})
	_, err = c.GetDepositOrder(bg, strings.Repeat("a", 64))
	bad = as[*BadRequestError](t, err)
	if bad.Details != nil || !strings.Contains(bad.Error(), "Invalid deposit hash") {
		t.Fatal(bad)
	}

	f.addPlan(step{Method: "GET", Path: "/energy/info", Status: 200, Text: str("<html>oops</html>")})
	_, err = c.GetEnergyInfo(bg, nil)
	api = as[*APIError](t, err)
	eq(t, api.Status, 200)

	wrong, _ := New(WithAPIKey("TEST-WRONG-KEY-0123456789"), WithBaseURL(f.URL))
	_, err = wrong.GetBalance(bg)
	eq(t, as[*AuthenticationError](t, err).Status, 401)

	if _, err := c.CreateOrder(bg, order("same")); err != nil {
		t.Fatal(err)
	}
	changed := order("same")
	changed.ResourceValue = 70000
	_, err = c.CreateOrder(bg, changed)
	eq(t, as[*ConflictError](t, err).Code, "idempotency_conflict")
	priced := order("p")
	priced.ExpectedPrice = 40
	_, err = c.CreateOrder(bg, priced)
	conflict := as[*ConflictError](t, err)
	eq(t, conflict.Code, "price_changed")
	eq(t, conflict.Details["energyUnitPriceInSun"].(json.Number), "38")

	f.addPlan(step{Method: "GET", Path: "/account/info", Status: 418, JSON: map[string]any{"code": "brand_new_code", "message": "x"}})
	_, err = c.GetAccountInfo(bg)
	api = as[*APIError](t, err)
	eq(t, api.Status, 418)
	eq(t, api.Code, "brand_new_code")
	eq(t, f.chargeCount(), 1)
}

func TestRateLimitRetryAfter(t *testing.T) {
	f := newFake(t)
	c, l := newClient(t, f)
	f.addPlan(step{Method: "POST", Path: "/energy/order", Status: 429, JSON: map[string]any{"code": "rate_limited", "message": "slow down"},
		Headers: map[string]*string{"Retry-After": str("1")}})
	started := time.Now()
	accepted, err := c.CreateOrder(bg, order("rl-1"))
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(started) < 900*time.Millisecond {
		t.Fatal("did not wait for Retry-After")
	}
	eq(t, accepted.ID, 1000)
	posts := f.posts("/energy/order")
	eq(t, len(posts), 2)
	eq(t, posts[0].Body, posts[1].Body)
	found := false
	for _, e := range l.all() {
		found = found || (e.Event == "retry" && e.Status == 429 && e.Delay == time.Second)
	}
	if !found {
		t.Fatal("no retry event")
	}

	strict, _ := newClient(t, f, WithMaxRetryDelay(5*time.Second))
	f.addPlan(step{Method: "GET", Path: "/account/balance", Status: 429, JSON: map[string]any{"code": "rate_limited", "message": "x"},
		Headers: map[string]*string{"Retry-After": str("120")}})
	_, err = strict.GetBalance(bg)
	rate := as[*RateLimitError](t, err)
	eq(t, *rate.RetryAfter, 120)
	eq(t, rate.Code, "rate_limited")
}

func TestServiceUnavailable(t *testing.T) {
	f := newFake(t)
	c, _ := newClient(t, f)
	f.addPlan(step{Method: "POST", Path: "/energy/order", Status: 503, JSON: map[string]any{"code": "check_unavailable", "message": "x"},
		Headers: map[string]*string{"Retry-After": str("0")}})
	accepted, err := c.CreateOrder(bg, order("u-1"))
	if err != nil {
		t.Fatal(err)
	}
	eq(t, accepted.ID, 1000)
	for i := 0; i < 3; i++ {
		f.addPlan(step{Method: "POST", Path: "/energy/order", Status: 503, JSON: map[string]any{"code": "system_inactive", "message": "paused"},
			Headers: map[string]*string{"Retry-After": str("0")}})
	}
	_, err = c.CreateOrder(bg, order("u-2"))
	eq(t, as[*ServiceUnavailableError](t, err).Code, "system_inactive")
	eq(t, f.chargeCount(), 1)
}

func TestServerErrorsOnPurchaseAreNotRepeated(t *testing.T) {
	steps := []step{
		{Status: 500, JSON: map[string]any{"title": "x"}},
		{Status: 502, Text: str("<html>bad gateway</html>")},
		{Status: 504, Text: str("<html>timeout</html>")},
		{Status: 301, JSON: map[string]any{}, Headers: map[string]*string{"Location": str("https://example.com/")}},
	}
	for _, s := range steps {
		t.Run(fmt.Sprint(s.Status), func(t *testing.T) {
			f := newFake(t)
			c, _ := newClient(t, f)
			s.Method, s.Path = "POST", "/energy/order"
			f.addPlan(s)
			_, err := c.CreateOrder(bg, order("o-1"))
			unknown(t, err, s.Status)
			eq(t, len(f.posts("/energy/order")), 1)
		})
	}
}

func TestUnknownFieldsAndStatuses(t *testing.T) {
	f := newFake(t)
	c, _ := newClient(t, f)
	info, err := c.GetEnergyInfo(bg, nil)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, fmt.Sprint(info.Raw["brandNewField"]), "map[nested:true]")
	f.set(func(f *fakeServer) { f.statusSequence = []string{"Created", "QuantumQueued", "ResourcesDelegated"} })
	result, err := c.BuyAndWait(bg, order("o-1"), fast(5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	eq(t, result.Status(), "ResourcesDelegated")
	eq(t, IsFinalStatus("QuantumQueued", KindAPI), false)
	eq(t, IsFinalStatus("Failed", KindDeposit), true)
	eq(t, IsFinalStatus("Failed", KindAPI), false)
}

func TestKeyNeverLeaks(t *testing.T) {
	f := newFake(t)
	c, l := newClient(t, f)
	f.set(func(f *fakeServer) { f.leakKey = true; f.balanceSun = 0 })
	var errs []error
	_, err := c.CreateOrder(bg, order("o-1"))
	errs = append(errs, err)
	offline, _ := New(WithAPIKey(testKey), WithBaseURL("http://127.0.0.1:1/api/v1"), WithMaxRetries(1), WithMaxRetryDelay(10*time.Millisecond), WithLogger(l.add))
	_, err = offline.GetBalance(bg)
	errs = append(errs, err)
	_, err = offline.CreateOrder(bg, order("x"))
	errs = append(errs, err)
	for _, e := range errs {
		if e == nil {
			t.Fatal("no error")
		}
		for _, text := range []string{e.Error(), fmt.Sprintf("%+v", e), fmt.Sprintf("%#v", e)} {
			if strings.Contains(text, testKey) {
				t.Fatalf("key in %q", text)
			}
		}
	}
	if !strings.Contains(errs[0].Error(), "[REDACTED]") {
		t.Fatal(errs[0])
	}
	if strings.Contains(fmt.Sprintf("%#v", l.all()), testKey) {
		t.Fatal("key in logs")
	}
	for _, text := range []string{fmt.Sprint(c), fmt.Sprintf("%v %+v %#v %s %q", c, c, c, c, c), fmt.Sprintf("%+v", *c)} {
		if strings.Contains(text, testKey) {
			t.Fatalf("key in %q", text)
		}
	}
	for _, r := range f.seen() {
		if strings.Contains(r.URL, testKey) {
			t.Fatal("key in URL")
		}
	}
}

func TestRedirectRefused(t *testing.T) {
	f := newFake(t)
	other := newFake(t)
	c, _ := newClient(t, f)
	f.addPlan(step{Method: "GET", Path: "/account/balance", Status: 302, JSON: map[string]any{}, Headers: map[string]*string{"Location": str(other.URL + "/account/balance")}})
	_, err := c.GetBalance(bg)
	api := as[*APIError](t, err)
	eq(t, api.Status, 302)
	if !strings.Contains(api.Error(), "redirect refused") {
		t.Fatal(api)
	}
	eq(t, len(other.seen()), 0)
}

func TestArgumentsCheckedBeforeSending(t *testing.T) {
	f := newFake(t)
	c, _ := newClient(t, f)
	calls := map[string]func() error{
		"no client order id": func() error {
			_, err := c.CreateOrder(bg, CreateOrderRequest{ReceiveAddress: address, ResourceValue: 65000})
			return err
		},
		"65 characters":        func() error { _, err := c.CreateOrder(bg, order(strings.Repeat("x", 65))); return err },
		"40 astral characters": func() error { _, err := c.CreateOrder(bg, order(strings.Repeat("\U0001F600", 40))); return err },
		"31999": func() error {
			r := order("x")
			r.ResourceValue = 31999
			_, err := c.CreateOrder(bg, r)
			return err
		},
		"no address": func() error {
			_, err := c.CreateOrder(bg, CreateOrderRequest{ResourceValue: 65000, ClientOrderID: "x"})
			return err
		},
		"batch no id": func() error { _, err := c.CreateOrders(bg, CreateOrdersRequest{Items: batch("").Items}); return err },
		"item address": func() error {
			_, err := c.CreateOrders(bg, CreateOrdersRequest{ClientOrderID: "x", Items: []BatchItem{{Transfers: 1}}})
			return err
		},
		"31 transfers": func() error {
			_, err := c.CreateOrders(bg, CreateOrdersRequest{ClientOrderID: "x", Items: []BatchItem{{ReceiveAddress: address, Transfers: 31}}})
			return err
		},
		"no amount": func() error {
			_, err := c.CreateOrders(bg, CreateOrdersRequest{ClientOrderID: "x", Items: []BatchItem{{ReceiveAddress: address}}})
			return err
		},
		"mixed amounts": func() error {
			_, err := c.CreateOrders(bg, CreateOrdersRequest{ClientOrderID: "x", Items: []BatchItem{{ReceiveAddress: address, Transfers: 1}, {ReceiveAddress: address, ResourceValue: 40000}}})
			return err
		},
		"both amounts": func() error {
			_, err := c.Quote(bg, QuoteRequest{Items: []BatchItem{{ReceiveAddress: address, ResourceValue: 100, Transfers: 1}}})
			return err
		},
		"21 items": func() error {
			_, err := c.CreateOrders(bg, CreateOrdersRequest{ClientOrderID: "x", Items: make([]BatchItem, 21)})
			return err
		},
		"limit 101":   func() error { _, err := c.ListOrders(bg, &ListOrdersOptions{Limit: 101}); return err },
		"page -1":     func() error { _, err := c.ListOrders(bg, &ListOrdersOptions{Page: -1}); return err },
		"order id 0":  func() error { _, err := c.GetOrder(bg, 0); return err },
		"deposit ../": func() error { _, err := c.GetDepositOrder(bg, "../account/info"); return err },
		"expected -1": func() error {
			r := order("x")
			r.ExpectedPrice = -1
			_, err := c.CreateOrder(bg, r)
			return err
		},
		"negative wait": func() error { _, err := c.BuyAndWait(bg, order("x"), &WaitOptions{Timeout: -1}); return err },
		"wait key": func() error {
			_, err := c.WaitForOrder(bg, 1000, &WaitOptions{ClientOrderID: "id-" + testKey})
			return err
		},
		"id with key": func() error { _, err := c.CreateOrder(bg, order("id-"+testKey)); return err },
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			err := call()
			if !errors.Is(err, ErrInvalidArgument) || errors.Is(err, ErrTrengy) {
				t.Fatalf("want an argument error, got %T: %v", err, err)
			}
			if strings.Contains(err.Error(), testKey) {
				t.Fatal("key in the message")
			}
		})
	}
	eq(t, len(f.seen()), 0)
	if _, err := c.CreateOrder(bg, order(strings.Repeat("\U0001F600", 32))); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ListOrders(bg, &ListOrdersOptions{Limit: 100}); err != nil {
		t.Fatal(err)
	}
	eq(t, len(f.seen()), 2)
}

func TestKeyedMethodsNeedKey(t *testing.T) {
	f := newFake(t)
	t.Setenv("TRENGY_API_KEY", "")
	anonymous, err := New(WithBaseURL(f.URL))
	if err != nil {
		t.Fatal(err)
	}
	info, err := anonymous.GetEnergyInfo(bg, nil)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, info.EnergyUnitPriceInSun, 38)
	deposit, err := anonymous.GetDepositOrder(bg, strings.Repeat("A", 64))
	if err != nil {
		t.Fatal(err)
	}
	eq(t, deposit.Status, "Pending")
	_, err = anonymous.GetBalance(bg)
	if !errors.Is(err, ErrTrengy) || !strings.Contains(err.Error(), "needs an API key") {
		t.Fatal(err)
	}
	for _, r := range f.seen() {
		if _, ok := r.Headers["x-api-key"]; ok {
			t.Fatal("key header sent")
		}
	}
}

func TestEveryMethodPath(t *testing.T) {
	f := newFake(t)
	c, _ := newClient(t, f)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	_, err := c.GetEnergyInfo(bg, &EnergyInfoOptions{Extended: true})
	must(err)
	_, err = c.GetDepositOrder(bg, strings.Repeat("b", 64))
	must(err)
	priced := order("all-1")
	priced.ExpectedPrice = 38
	accepted, err := c.CreateOrder(bg, priced)
	must(err)
	items := []BatchItem{{ReceiveAddress: address, Transfers: 1}, {ReceiveAddress: address, Transfers: 2}}
	orders, err := c.CreateOrders(bg, CreateOrdersRequest{Items: items, ClientOrderID: "batch-1"})
	must(err)
	eq(t, len(orders.Orders), 2)
	eq(t, orders.Replayed, false)
	orders, err = c.CreateOrders(bg, CreateOrdersRequest{Items: items, ClientOrderID: "batch-1"})
	must(err)
	eq(t, orders.Replayed, true)
	quote, err := c.Quote(bg, QuoteRequest{Items: []BatchItem{{ReceiveAddress: address, Transfers: 2}}})
	must(err)
	eq(t, *quote.Items[0].Transfers, 2)
	got, err := c.GetOrder(bg, accepted.ID)
	must(err)
	eq(t, got.ID, accepted.ID)
	page, err := c.ListOrders(bg, &ListOrdersOptions{Page: 1, Limit: 2})
	must(err)
	eq(t, len(page.Orders), 2)
	eq(t, page.HasMore, true)
	account, err := c.GetAccountInfo(bg)
	must(err)
	eq(t, account.RechargeAddress.Ready, true)
	balance, err := c.GetBalance(bg)
	must(err)
	if balance.Balance <= 0 {
		t.Fatal(balance)
	}
	recharge, err := c.GetRechargeAddress(bg)
	must(err)
	eq(t, *recharge.Address, address)
	eq(t, f.chargeCount(), 3)
	var paths []string
	for _, r := range f.seen() {
		paths = append(paths, r.Method+" "+strings.Replace(r.URL, "/api/v1", "", 1))
		eq(t, r.Headers["user-agent"], "trengy-go/0.1.0")
	}
	want := []string{
		"GET /energy/info?extended=1",
		"GET /energy/order/" + strings.Repeat("b", 64),
		"POST /energy/order",
		"POST /energy/orders",
		"POST /energy/orders",
		"POST /energy/quote",
		fmt.Sprintf("GET /energy/order/api/%d", accepted.ID),
		"GET /energy/orders?limit=2&page=1",
		"GET /account/info",
		"GET /account/balance",
		"GET /account/recharge-address",
	}
	if !reflect.DeepEqual(paths, want) {
		t.Fatalf("%q", paths)
	}
	eq(t, f.posts("/energy/order")[0].Body, `{"receiveAddress":"`+address+`","resourceValue":65000,"rentDurationInHours":1,"clientOrderId":"all-1","expectedPrice":38}`)
	eq(t, f.posts("/energy/orders")[0].Body, `{"items":[{"receiveAddress":"`+address+`","transfers":1},{"receiveAddress":"`+address+`","transfers":2}],"rentDurationInHours":1,"clientOrderId":"batch-1"}`)
	eq(t, f.posts("/energy/quote")[0].Body, `{"items":[{"receiveAddress":"`+address+`","transfers":2}],"rentDurationInHours":1}`)
}

func TestBaseURLAndKeyRules(t *testing.T) {
	bad := [][]Option{
		{WithBaseURL("http://trengy.io/api/v1")},
		{WithBaseURL("https://user:pass@trengy.io/api/v1")},
		{WithBaseURL("https://trengy.io/api/v1?x=1")},
		{WithAPIKey("a\r\nX-Evil: 1-0123456789")},
		{WithAPIKey("ключ-секрет-1234567890")},
		{WithAPIKey("key with space 0123456789")},
		{WithAPIKey("short-key")},
		{WithMaxRetries(-1)},
		{WithMaxRetries(11)},
		{WithTimeout(0)},
		{WithMaxRetryDelay(-time.Second)},
	}
	for i, options := range bad {
		_, err := New(options...)
		if !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("%d: %v", i, err)
		}
		for _, secret := range []string{"ключ-секрет", "key with space", "short-key", "X-Evil"} {
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("key shown: %v", err)
			}
		}
	}
	c, err := New()
	if err != nil {
		t.Fatal(err)
	}
	eq(t, c.BaseURL(), "https://trengy.io/api/v1")
}

func TestEnvironmentKeyOnlyWithTrengyIO(t *testing.T) {
	f := newFake(t)
	t.Setenv("TRENGY_API_KEY", testKey)
	other, _ := New(WithBaseURL(f.URL))
	eq(t, other.HasAPIKey(), false)
	_, err := other.GetBalance(bg)
	if err == nil || !strings.Contains(err.Error(), "only with https://trengy.io") {
		t.Fatal(err)
	}
	eq(t, len(f.seen()), 0)
	for _, base := range []string{"https://example.com/api/v1"} {
		c, _ := New(WithBaseURL(base))
		eq(t, c.HasAPIKey(), false)
	}
	for _, base := range []string{DefaultBaseURL, "https://trengy.io/api/v1/", "https://trengy.io:443/api/v1"} {
		c, _ := New(WithBaseURL(base))
		eq(t, c.HasAPIKey(), true)
	}
	explicit, _ := New(WithAPIKey(testKey), WithBaseURL(f.URL))
	eq(t, explicit.HasAPIKey(), true)
	_ = os.Unsetenv("TRENGY_API_KEY")
}

func TestOptionsPauseLimit(t *testing.T) {
	f := newFake(t)
	quick, _ := newClient(t, f, WithMaxRetryDelay(0))
	for i := 0; i < 3; i++ {
		f.addPlan(step{Method: "GET", Path: "/account/balance", Drop: true})
	}
	started := time.Now()
	_, err := quick.GetBalance(bg)
	as[*APIConnectionError](t, err)
	if time.Since(started) > 300*time.Millisecond {
		t.Fatal("pause not limited")
	}
	eq(t, len(f.seen()), 3)
}

func TestReadsRetry502And504(t *testing.T) {
	f := newFake(t)
	c, _ := newClient(t, f, WithMaxRetryDelay(10*time.Millisecond))
	f.addPlan(step{Method: "GET", Path: "/account/balance", Status: 502, Text: str("bad gateway")},
		step{Method: "GET", Path: "/account/balance", Status: 504, Text: str("timeout")})
	if _, err := c.GetBalance(bg); err != nil {
		t.Fatal(err)
	}
	eq(t, len(f.seen()), 3)
}

func TestContextCancelledBeforeSendingSendsNothing(t *testing.T) {
	f := newFake(t)
	c, _ := newClient(t, f)
	ctx, cancel := context.WithCancel(bg)
	cancel()
	_, err := c.CreateOrder(ctx, order("ctx-1"))
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	eq(t, len(f.seen()), 0)
}

func TestContextEndsWaitingAsWaitTimeout(t *testing.T) {
	f := newFake(t)
	f.set(func(f *fakeServer) { f.statusSequence = []string{"Created", "Pending"} })
	c, _ := newClient(t, f)
	accepted, err := c.CreateOrder(bg, order("ctx-2"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(bg, 150*time.Millisecond)
	defer cancel()
	_, err = c.WaitForOrder(ctx, accepted.ID, &WaitOptions{Timeout: time.Minute, PollInterval: 20 * time.Millisecond, ClientOrderID: "ctx-2"})
	e := as[*WaitTimeoutError](t, err)
	eq(t, e.OrderID, accepted.ID)
	eq(t, e.ClientOrderID, "ctx-2")
}

func TestAnswersKeepJSONNumbersExact(t *testing.T) {
	var info EnergyInfo
	if err := json.Unmarshal([]byte(`{"energyUnitPriceInSun":38,"x":1}`), &info); err != nil {
		t.Fatal(err)
	}
	eq(t, info.EnergyUnitPriceInSun, 38)
	eq(t, info.Raw["x"].(json.Number), "1")
}

func TestLargeIntegersAreReadExactly(t *testing.T) {
	f := newFake(t)
	c, _ := New(WithAPIKey(testKey), WithBaseURL(f.URL))
	f.addPlan(step{Method: "GET", Path: "/energy/info", Status: 200, Text: str(`{"isSystemActive":true,` +
		`"maximumEnergyAvailable":9007199254740993,"energyUnitPriceInSun":38,"minEnergyOrderAmount":32000,` +
		`"newField":12345678901234567890,"price":1.5}`)})
	info, err := c.GetEnergyInfo(bg, nil)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, info.MaximumEnergyAvailable, int64(9007199254740993))
	eq(t, info.Raw["maximumEnergyAvailable"].(json.Number), "9007199254740993")
	eq(t, info.Raw["newField"].(json.Number), "12345678901234567890")
	eq(t, info.Raw["price"].(json.Number), "1.5")

	// An error answer keeps large integers in Details too.
	f.addPlan(step{Method: "GET", Path: "/energy/info", Status: 400, Text: str(`{"code":"x","newField":12345678901234567890}`)})
	_, err = c.GetEnergyInfo(bg, nil)
	eq(t, as[*APIError](t, err).Details["newField"].(json.Number), "12345678901234567890")
}

func TestWholeReadsTheExactNumber(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want int64
		ok   bool
	}{
		{"17", 17, true}, {"17.0", 17, true}, {"1.7e1", 17, true}, {"170e-1", 17, true}, {"0", 0, true},
		{"9007199254740991", 9007199254740991, true}, {"9007199254740991.000", 9007199254740991, true},
		{"9007199254740992", 0, false}, {"9007199254740993", 0, false}, {"12345678901234567890", 0, false},
		{"4503599627370495.5", 0, false}, {"17.5", 0, false}, {"1e400", 0, false}, {"1e999999999", 0, false},
		{"-1", 0, false}, {"0.5e1", 5, true}, {"5e-1", 0, false},
	} {
		got, ok := whole(json.Number(tc.in), 0)
		if got != tc.want || ok != tc.ok {
			t.Errorf("whole(%s) = %d, %v; want %d, %v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}
