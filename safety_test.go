package trengy

// Purchase outcome, waiting and key handling: the same cases as the safety tests of trengy-python.

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

const (
	orderPath  = "/energy/order"
	batchPath  = "/energy/orders"
	statusPath = "/energy/order/api/*"
	jsonType   = "application/json"
	problem    = "application/problem+json"
)

type answerCase struct {
	name        string
	status      int
	contentType string
	body        any // a string is sent as it is
}

func documentedRefusals() []answerCase {
	var cases []answerCase
	for _, code := range []string{"insufficient_balance", "invalid_address", "receiver_not_activated", "invalid_resource_value",
		"invalid_rent_duration", "invalid_client_order_id", "key_daily_limit", "invalid_request"} {
		cases = append(cases, answerCase{"400 " + code, 400, jsonType, map[string]any{"code": code, "message": "x"}})
	}
	return append(cases,
		answerCase{"400 charset parameter", 400, "application/json; charset=utf-8", map[string]any{"code": "insufficient_balance", "message": "x"}},
		answerCase{"400 validation problem", 400, problem, map[string]any{"title": "One or more validation errors occurred.", "status": 400, "errors": map[string]any{"resourceValue": []any{"too small"}}}},
		answerCase{"401 problem", 401, problem, map[string]any{"title": "Unauthorized"}},
		answerCase{"401 HTML", 401, "text/html", "<html>Unauthorized</html>"},
		answerCase{"403 forbidden", 403, jsonType, map[string]any{"code": "forbidden", "message": "x"}},
		answerCase{"403 recipient_not_allowed", 403, jsonType, map[string]any{"code": "recipient_not_allowed", "message": "x"}},
		answerCase{"409 idempotency_conflict", 409, jsonType, map[string]any{"code": "idempotency_conflict", "message": "x"}},
		answerCase{"409 price_changed", 409, jsonType, map[string]any{"code": "price_changed", "message": "x"}},
		answerCase{"429 rate_limited", 429, jsonType, map[string]any{"code": "rate_limited", "message": "x"}},
		answerCase{"503 system_inactive", 503, jsonType, map[string]any{"code": "system_inactive", "message": "x"}},
		answerCase{"503 check_unavailable", 503, jsonType, map[string]any{"code": "check_unavailable", "message": "x"}},
	)
}

func undocumentedAnswers() []answerCase {
	forbiddenText, _ := json.Marshal(map[string]any{"code": "forbidden", "message": "x"})
	return []answerCase{
		{"403 HTML from a gateway", 403, "text/html", "<html>Forbidden</html>"},
		{"409 rate_limited", 409, jsonType, map[string]any{"code": "rate_limited", "message": "x"}},
		{"400 application/json with errors", 400, jsonType, map[string]any{"errors": map[string]any{"upstream": "unavailable"}}},
		{"400 application/json with validation-shaped errors", 400, jsonType, map[string]any{"errors": map[string]any{"resourceValue": []any{"too small"}}}},
		{"400 problem with errors that are not string arrays", 400, problem, map[string]any{"errors": map[string]any{"upstream": "unavailable"}}},
		{"400 problem with empty errors", 400, problem, map[string]any{"errors": map[string]any{}}},
		{"400 problem with a code", 400, problem, map[string]any{"code": "insufficient_balance", "message": "x"}},
		{"400 forbidden (a 403 code)", 400, jsonType, map[string]any{"code": "forbidden", "message": "x"}},
		{"403 insufficient_balance (a 400 code)", 403, jsonType, map[string]any{"code": "insufficient_balance", "message": "x"}},
		{"403 JSON without a code", 403, jsonType, map[string]any{"message": "x"}},
		{"403 forbidden as text/plain", 403, "text/plain", string(forbiddenText)},
		{"429 price_changed (a 409 code)", 429, jsonType, map[string]any{"code": "price_changed", "message": "x"}},
		{"400 HTML", 400, "text/html", "<html>Bad Request</html>"},
		{"400 unknown code", 400, jsonType, map[string]any{"code": "brand_new_code", "message": "x"}},
		{"409 without a code", 409, jsonType, map[string]any{"message": "x"}},
	}
}

func (a answerCase) step(path string) step {
	s := step{Method: "POST", Path: path, Status: a.status, Headers: map[string]*string{"Content-Type": str(a.contentType)}}
	if text, ok := a.body.(string); ok {
		s.Text = str(text)
	} else {
		s.JSON = a.body
	}
	return s
}

type purchase struct {
	path string
	call func(*Client, string) error
}

func purchases() map[string]purchase {
	return map[string]purchase{
		"CreateOrder": {orderPath, func(c *Client, cid string) error { _, err := c.CreateOrder(bg, order(cid)); return err }},
		"CreateOrders": {batchPath, func(c *Client, cid string) error {
			_, err := c.CreateOrders(bg, CreateOrdersRequest{ClientOrderID: cid, Items: []BatchItem{{ReceiveAddress: address, Transfers: 1}}})
			return err
		}},
	}
}

func TestDocumentedRefusalsStayRefusals(t *testing.T) {
	for name, p := range purchases() {
		for _, a := range documentedRefusals() {
			t.Run(name+"/"+a.name, func(t *testing.T) {
				f := newFake(t)
				c, _ := newClient(t, f, WithMaxRetries(0))
				f.addPlan(a.step(p.path))
				err := p.call(c, "c3-r")
				var outcome *PurchaseOutcomeUnknownError
				if errors.As(err, &outcome) {
					t.Fatal(err)
				}
				eq(t, as[*APIError](t, err).Status, a.status)
				eq(t, f.chargeCount(), 0)
			})
		}
	}
}

func TestUndocumentedAnswersAreUnknown(t *testing.T) {
	for name, p := range purchases() {
		for _, a := range undocumentedAnswers() {
			t.Run(name+"/"+a.name, func(t *testing.T) {
				f := newFake(t)
				c, _ := newClient(t, f, WithMaxRetries(0))
				f.addPlan(a.step(p.path))
				err := p.call(c, "c3-u")
				unknown(t, err, a.status)
				var api *APIError
				if errors.As(err, &api) {
					t.Fatal("an unknown outcome must not be an *APIError")
				}
			})
		}
	}
}

func TestCutBodies(t *testing.T) {
	for name, p := range purchases() {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			c, _ := newClient(t, f, WithMaxRetries(0))
			f.addPlan(step{Method: "POST", Path: p.path, Status: 401, JSON: map[string]any{"title": "Unauthorized", "detail": strings.Repeat("x", 200)}, PartialBody: true})
			eq(t, as[*AuthenticationError](t, p.call(c, "c3-c")).Status, 401)
			f.addPlan(step{Method: "POST", Path: p.path, Status: 403, JSON: map[string]any{"code": "forbidden", "message": strings.Repeat("x", 200)}, PartialBody: true})
			unknown(t, p.call(c, "c3-c"), 403)
		})
	}
}

func TestUnknownOutcomeIsNotAnAPIError(t *testing.T) {
	f := newFake(t)
	c, _ := newClient(t, f, WithMaxRetries(0))
	f.addPlan(step{Method: "POST", Path: orderPath, Status: 500, JSON: map[string]any{"title": "x"}})
	_, err := c.CreateOrder(bg, order("x"))
	var api *APIError
	if errors.As(err, &api) {
		t.Fatal("errors.As finds an *APIError in an unknown outcome")
	}
	if !errors.Is(err, ErrTrengy) {
		t.Fatal("not ErrTrengy")
	}
}

func TestBatchAcceptedLost429Then503(t *testing.T) {
	f := newFake(t)
	c, _ := newClient(t, f, WithMaxRetryDelay(20*time.Millisecond))
	f.addPlan(
		step{Method: "POST", Path: batchPath, DropAfterAccept: true},
		step{Method: "POST", Path: batchPath, Status: 429, JSON: map[string]any{"code": "rate_limited", "message": "x"}, Headers: map[string]*string{"Retry-After": str("0")}},
		step{Method: "POST", Path: batchPath, Status: 503, JSON: map[string]any{"code": "system_inactive", "message": "x"}, Headers: map[string]*string{"Retry-After": str("0"), "X-Request-Id": str("last-req")}},
	)
	_, err := c.CreateOrders(bg, batch("b-1"))
	e := unknown(t, err, 503)
	eq(t, e.Code, "system_inactive")
	eq(t, e.ClientOrderID, "b-1")
	eq(t, e.RequestID, "last-req")
	eq(t, f.chargeCount(), 2)
	eq(t, len(f.posts(batchPath)), 3)
}

func TestMixedSequencesAreUnknown(t *testing.T) {
	rl := step{Status: 429, JSON: map[string]any{"code": "rate_limited", "message": "x"}, Headers: map[string]*string{"Retry-After": str("0")}}
	cu := step{Status: 503, JSON: map[string]any{"code": "check_unavailable", "message": "x"}, Headers: map[string]*string{"Retry-After": str("0")}}
	cases := []struct {
		name   string
		steps  []step
		status int
		code   string
	}{
		{"lost, 429, 429", []step{rl, rl}, 429, "rate_limited"},
		{"lost, 503, 503", []step{cu, cu}, 503, "check_unavailable"},
		{"lost, 400", []step{{Status: 400, JSON: map[string]any{"code": "insufficient_balance", "message": "x"}}}, 400, "insufficient_balance"},
		{"lost, 400 without code", []step{{Status: 400, JSON: map[string]any{"title": "bad", "errors": map[string]any{}}, Headers: map[string]*string{"Content-Type": str(problem)}}}, 400, ""},
		{"lost, 401", []step{{Status: 401, JSON: map[string]any{"title": "Unauthorized"}}}, 401, ""},
		{"lost, 409", []step{{Status: 409, JSON: map[string]any{"code": "idempotency_conflict", "message": "x"}}}, 409, "idempotency_conflict"},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t)
			c, _ := newClient(t, f, WithMaxRetryDelay(20*time.Millisecond))
			f.addPlan(step{Method: "POST", Path: orderPath, DropAfterAccept: true})
			for _, s := range tc.steps {
				s.Method, s.Path = "POST", orderPath
				f.addPlan(s)
			}
			_, err := c.CreateOrder(bg, order(fmt.Sprintf("mix-%d", i)))
			eq(t, unknown(t, err, tc.status).Code, tc.code)
			posts := f.posts(orderPath)
			for _, p := range posts {
				eq(t, p.Body, posts[0].Body)
			}
			eq(t, f.chargeCount(), 1)
		})
	}
}

func Test503WithoutDocumentedCodeIsUnknown(t *testing.T) {
	f := newFake(t)
	c, _ := newClient(t, f, WithMaxRetryDelay(20*time.Millisecond))
	for i := 0; i < 3; i++ {
		f.addPlan(step{Method: "POST", Path: orderPath, Status: 503, Text: str("<html>overloaded</html>"), Headers: map[string]*string{"Retry-After": str("0")}})
	}
	_, err := c.CreateOrder(bg, order("x"))
	eq(t, unknown(t, err, 503).Code, "")
	eq(t, len(f.posts(orderPath)), 3)
}

func TestRefusalsToTheEndStayRefusals(t *testing.T) {
	f := newFake(t)
	c, _ := newClient(t, f, WithMaxRetryDelay(20*time.Millisecond))
	for i := 0; i < 3; i++ {
		f.addPlan(step{Method: "POST", Path: orderPath, Status: 429, JSON: map[string]any{"code": "rate_limited", "message": "x"}, Headers: map[string]*string{"Retry-After": str("0")}})
	}
	_, err := c.CreateOrder(bg, order("r-1"))
	as[*RateLimitError](t, err)
	for i := 0; i < 3; i++ {
		f.addPlan(step{Method: "POST", Path: orderPath, Status: 503, JSON: map[string]any{"code": "check_unavailable", "message": "x"}, Headers: map[string]*string{"Retry-After": str("0")}})
	}
	_, err = c.CreateOrder(bg, order("r-2"))
	as[*ServiceUnavailableError](t, err)
	f.addPlan(step{Method: "POST", Path: orderPath, Status: 403, JSON: map[string]any{"code": "forbidden", "message": "x"}})
	_, err = c.CreateOrder(bg, order("r-3"))
	as[*PermissionDeniedError](t, err)
	eq(t, f.chargeCount(), 0)
}

func TestUnreadableConfirmationIsUnknownWithoutPolling(t *testing.T) {
	for _, text := range []string{"{}", "null", `{"id":"7","status":"Created","chargedInSun":1}`, "<html>ok</html>",
		`{"id":7.5,"status":"Created","chargedInSun":1}`, `{"id":9007199254740993,"status":"Created","chargedInSun":1}`,
		`{"id":7,"status":"Created","chargedInSun":9007199254740993}`, `{"id":7,"status":"Created","chargedInSun":1.5}`} {
		t.Run(text, func(t *testing.T) {
			f := newFake(t)
			c, _ := newClient(t, f)
			f.addPlan(step{Method: "POST", Path: orderPath, Status: 200, Text: str(text), Headers: map[string]*string{"Content-Type": str(jsonType)}})
			_, err := c.BuyAndWait(bg, order("c-1"), fast(time.Second))
			unknown(t, err, 200)
			eq(t, len(f.statusGets()), 0)
		})
	}
}

func TestBatchWithoutOneOrderPerItemIsUnknown(t *testing.T) {
	f := newFake(t)
	c, _ := newClient(t, f)
	for i, body := range []any{
		map[string]any{"chargedInSun": 1, "replayed": false},
		map[string]any{"orders": []any{map[string]any{"id": 1, "status": "Created"}}, "chargedInSun": 1},
		map[string]any{"orders": map[string]any{"0": map[string]any{"id": 1, "status": "Created"}, "1": map[string]any{"id": 2, "status": "Created"}}, "chargedInSun": 1},
	} {
		f.addPlan(step{Method: "POST", Path: batchPath, Status: 200, JSON: body})
		_, err := c.CreateOrders(bg, batch(fmt.Sprintf("bb-%d", i)))
		unknown(t, err, 200)
	}
}

func TestWholeFloatIsAWholeNumber(t *testing.T) {
	f := newFake(t)
	c, _ := newClient(t, f)
	f.addPlan(step{Method: "POST", Path: orderPath, Status: 200, Text: str(`{"id":17.0,"status":"Created","chargedInSun":32000.0,"priceInSun":38.0,"balance":1.5}`)})
	accepted, err := c.CreateOrder(bg, order("w-17"))
	if err != nil {
		t.Fatal(err)
	}
	eq(t, accepted.ID, 17)
	eq(t, accepted.ChargedInSun, 32000)
}

func TestCutBodyIsALostConnection(t *testing.T) {
	f := newFake(t)
	c, _ := newClient(t, f, WithMaxRetryDelay(20*time.Millisecond))
	f.addPlan(step{Method: "POST", Path: orderPath, PartialBody: true})
	accepted, err := c.CreateOrder(bg, order("cut-1"))
	if err != nil {
		t.Fatal(err)
	}
	eq(t, accepted.ID, 1000)
	eq(t, f.chargeCount(), 1)
	posts := f.posts(orderPath)
	eq(t, len(posts), 2)
	eq(t, posts[0].Body, posts[1].Body)
	for i := 0; i < 3; i++ {
		f.addPlan(step{Method: "POST", Path: batchPath, PartialBody: true, Headers: map[string]*string{"X-Request-Id": str("cut-req")}})
	}
	_, err = c.CreateOrders(bg, batch("cut-2"))
	e := unknown(t, err, 200)
	eq(t, e.RequestID, "cut-req")
}

func TestSlowStatusRequestIsCut(t *testing.T) {
	f := newFake(t)
	f.set(func(f *fakeServer) { f.statusSequence = []string{"ResourcesDelegated"} })
	c, _ := newClient(t, f)
	accepted, _ := c.CreateOrder(bg, order("w-1"))
	f.addPlan(step{Method: "GET", Path: statusPath, Delay: 1500 * time.Millisecond})
	started := time.Now()
	_, err := c.WaitForOrder(bg, accepted.ID, &WaitOptions{Timeout: 200 * time.Millisecond, PollInterval: 10 * time.Millisecond})
	eq(t, as[*WaitTimeoutError](t, err).OrderID, accepted.ID)
	if time.Since(started) > 800*time.Millisecond {
		t.Fatal(time.Since(started))
	}
}

func TestSlowBodyIsCut(t *testing.T) {
	f := newFake(t)
	f.set(func(f *fakeServer) { f.statusSequence = []string{"ResourcesDelegated"} })
	c, _ := newClient(t, f)
	accepted, _ := c.CreateOrder(bg, order("w-1b"))
	f.addPlan(step{Method: "GET", Path: statusPath, SlowBody: 1500 * time.Millisecond})
	started := time.Now()
	_, err := c.WaitForOrder(bg, accepted.ID, &WaitOptions{Timeout: 300 * time.Millisecond, PollInterval: 10 * time.Millisecond})
	as[*WaitTimeoutError](t, err)
	if time.Since(started) > 800*time.Millisecond {
		t.Fatal(time.Since(started))
	}
}

func TestRetryAfterLongerThanTimeLeft(t *testing.T) {
	f := newFake(t)
	c, _ := newClient(t, f)
	accepted, _ := c.CreateOrder(bg, order("w-2"))
	f.addPlan(step{Method: "GET", Path: statusPath, Status: 429, JSON: map[string]any{"code": "rate_limited", "message": "x"}, Headers: map[string]*string{"Retry-After": str("5")}})
	started := time.Now()
	_, err := c.WaitForOrder(bg, accepted.ID, &WaitOptions{Timeout: time.Second, PollInterval: 10 * time.Millisecond})
	as[*WaitTimeoutError](t, err)
	if time.Since(started) > 600*time.Millisecond {
		t.Fatal(time.Since(started))
	}
	eq(t, len(f.statusGets()), 1)
}

func TestNoRequestAfterTheLimit(t *testing.T) {
	f := newFake(t)
	f.set(func(f *fakeServer) { f.statusSequence = []string{"Created", "Pending"} })
	c, _ := newClient(t, f)
	accepted, _ := c.CreateOrder(bg, order("w-3"))
	started := time.Now()
	_, err := c.WaitForOrder(bg, accepted.ID, &WaitOptions{Timeout: 250 * time.Millisecond, PollInterval: 100 * time.Millisecond})
	as[*WaitTimeoutError](t, err)
	for _, r := range f.statusGets() {
		if r.At.Sub(started) >= 250*time.Millisecond {
			t.Fatal("a request after the limit")
		}
	}
	if time.Since(started) > 300*time.Millisecond {
		t.Fatal(time.Since(started))
	}
}

func TestAnswerAfterTheDeadlineIsNotUsed(t *testing.T) {
	f := newFake(t)
	f.set(func(f *fakeServer) { f.statusSequence = []string{"Created", "ResourcesDelegated"} })
	c, _ := newClient(t, f)
	accepted, _ := c.CreateOrder(bg, order("g-1"))
	// The logger runs after the answer is read: it delays the answer beyond the deadline.
	slow, _ := newClient(t, f, WithLogger(func(e LogEvent) {
		if e.Event == "response" {
			time.Sleep(120 * time.Millisecond)
		}
	}))
	_, err := slow.WaitForOrder(bg, accepted.ID, &WaitOptions{Timeout: 55 * time.Millisecond, PollInterval: 10 * time.Millisecond})
	as[*WaitTimeoutError](t, err)
}

func TestCheckFailsAfterAcceptance(t *testing.T) {
	f := newFake(t)
	c, _ := newClient(t, f)
	f.addPlan(step{Method: "GET", Path: statusPath, Status: 401, JSON: map[string]any{"title": "Unauthorized"}})
	_, err := c.BuyAndWait(bg, order("o-17"), fast(time.Second))
	e := as[*OrderCheckFailedError](t, err)
	eq(t, e.OrderID, 1000)
	eq(t, e.ClientOrderID, "o-17")
	eq(t, e.LastStatus, "")
	as[*AuthenticationError](t, e.Cause)
	if !strings.Contains(e.Error(), "was accepted") {
		t.Fatal(e)
	}
	var api *APIError
	if errors.As(err, &api) {
		t.Fatal("errors.As finds the cause: it would read as a refusal")
	}
	eq(t, f.chargeCount(), 1)
}

func TestStatusOfAnotherOrderIsCheckFailed(t *testing.T) {
	for name, body := range map[string]any{
		"another id": map[string]any{"id": 999, "status": "ResourcesDelegated"},
		"no id":      map[string]any{"status": "ResourcesDelegated"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			c, _ := newClient(t, f)
			f.addPlan(step{Method: "GET", Path: statusPath, Status: 200, JSON: body})
			_, err := c.BuyAndWait(bg, order("b-1"), fast(time.Second))
			eq(t, as[*OrderCheckFailedError](t, err).OrderID, 1000)
		})
	}
}

func TestFinalStatusOfThePurchaseAnswerIsReturnedWithoutGet(t *testing.T) {
	f := newFake(t)
	c, _ := newClient(t, f)
	f.addPlan(step{Method: "POST", Path: orderPath, Status: 200, JSON: map[string]any{"id": 1000, "status": "Refunded", "chargedInSun": 0, "priceInSun": 38, "balance": 1}},
		step{Method: "GET", Path: statusPath, Status: 401, JSON: map[string]any{"title": "Unauthorized"}})
	result, err := c.BuyAndWait(bg, order("b-2"), fast(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	eq(t, result.Status(), "Refunded")
	if result.Order != nil {
		t.Fatal("Order must be nil")
	}
	eq(t, len(f.statusGets()), 0)
}

func TestWaitOptionsCheckedBeforePurchase(t *testing.T) {
	f := newFake(t)
	c, _ := newClient(t, f)
	for _, opts := range []*WaitOptions{{Timeout: -1}, {PollInterval: -time.Second}} {
		_, err := c.BuyAndWait(bg, order("a-1"), opts)
		if !errors.Is(err, ErrInvalidArgument) {
			t.Fatal(err)
		}
	}
	eq(t, len(f.seen()), 0)
}

func TestKeyRemovedFromEveryFieldAndLog(t *testing.T) {
	f := newFake(t)
	c, l := newClient(t, f, WithMaxRetryDelay(20*time.Millisecond))
	f.set(func(f *fakeServer) { f.echoKey = true; f.balanceSun = 0 })
	var errs []error
	_, err := c.CreateOrder(bg, order("k-1"))
	errs = append(errs, err)
	f.addPlan(step{Method: "GET", Path: "/account/info", Status: 400, JSON: map[string]any{"code": "x"}, Headers: map[string]*string{"X-Request-Id": nil}})
	_, err = c.GetAccountInfo(bg)
	errs = append(errs, err)
	f.addPlan(step{Method: "POST", Path: orderPath, DropAfterAccept: true}, step{Method: "POST", Path: orderPath, Status: 400, JSON: map[string]any{"code": "insufficient_balance"}})
	_, err = c.CreateOrder(bg, order("k-2"))
	errs = append(errs, err)
	unknown(t, errs[2], 400)
	for _, e := range errs {
		for _, text := range []string{e.Error(), fmt.Sprintf("%+v", e), fmt.Sprintf("%#v", e)} {
			if strings.Contains(text, testKey) {
				t.Fatalf("key in %q", text)
			}
		}
		var api *APIError
		if errors.As(e, &api) {
			if b, _ := json.Marshal(api.Details); strings.Contains(string(b), testKey) {
				t.Fatal("key in details")
			}
		}
	}
	eq(t, as[*APIError](t, errs[1]).RequestID, "body-[REDACTED]")
	eq(t, unknown(t, errs[0], 400).RequestID, "hdr-[REDACTED]")
	eq(t, unknown(t, errs[0], 400).Code, "code-[REDACTED]")
	if strings.Contains(fmt.Sprintf("%#v", l.all()), testKey) {
		t.Fatal("key in logs")
	}
}

func TestLastStatusNeverCarriesTheKey(t *testing.T) {
	f := newFake(t)
	f.set(func(f *fakeServer) { f.statusSequence = []string{"Created", "Pending"} })
	c, _ := newClient(t, f)
	accepted, _ := c.CreateOrder(bg, order("f-1"))
	f.addPlan(step{Method: "GET", Path: statusPath, Status: 200, JSON: map[string]any{"id": accepted.ID, "status": "Pending-" + testKey}})
	_, err := c.WaitForOrder(bg, accepted.ID, &WaitOptions{Timeout: 100 * time.Millisecond, PollInterval: 10 * time.Millisecond})
	e := as[*WaitTimeoutError](t, err)
	if e.LastStatus == "" || strings.Contains(e.LastStatus+e.Error(), testKey) {
		t.Fatal(e)
	}
}

func TestCleaningKeepsFieldNamesAndNumbers(t *testing.T) {
	f := newFake(t)
	key := "maximumEnergyAvailable"
	c, _ := New(WithAPIKey(key), WithBaseURL(f.URL))
	f.addPlan(step{Method: "GET", Path: "/energy/info", Status: 400, JSON: map[string]any{"code": "x", "maximumEnergyAvailable": 5, "note": "maximumEnergyAvailable"}})
	_, err := c.GetEnergyInfo(bg, nil)
	api := as[*APIError](t, err)
	eq(t, api.Details["maximumEnergyAvailable"].(json.Number), "5")
	eq(t, api.Details["note"].(string), "[REDACTED]")
	eq(t, api.Code, "x")
}
