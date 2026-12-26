package trengy

// A fake Trengy API for tests. It keeps orders in memory and charges a balance, so tests can count charges.
// Plan forces answers or dropped connections:
//
//   - Status with JSON or Text and Headers: a forced answer (a header set to nil is not sent);
//   - Drop: close the connection, nothing done;
//   - DropAfterAccept: do the work (charge), then close without an answer;
//   - PartialBody: do the work, send the headers and half a body, then close;
//   - Delay: wait before answering; SlowBody: wait between the two halves of the body.

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// testKey is a synthetic marker, not a real key format.
const testKey = "TEST-KEY-not-a-real-key-0123456789"
const address = "TXYZopYRdj2D9XRtbG411XZZ3kM5VkAeBf"

type step struct {
	Method          string
	Path            string // exact path without /api/v1, or a prefix when it ends with "*"
	Status          int
	JSON            any
	Text            *string
	Headers         map[string]*string
	Drop            bool
	DropAfterAccept bool
	PartialBody     bool
	Delay           time.Duration
	SlowBody        time.Duration
}

type seen struct {
	Method  string
	URL     string
	Headers map[string]string
	Body    string
	At      time.Time
}

type fakeOrder struct {
	id             int64
	clientOrderID  any
	receiveAddress string
	resourceValue  int64
	chargedInSun   int64
	polls          int
	sequence       []string
}

type fakeServer struct {
	URL      string
	listener net.Listener

	mu             sync.Mutex
	requests       []seen
	plan           []step
	orders         map[int64]*fakeOrder
	order          []int64
	byClientID     map[string]map[string]any
	charges        int
	nextID         int64
	price          int64
	balanceSun     int64
	statusSequence []string
	leakKey        bool
	echoKey        bool
}

func str(s string) *string { return &s }

func newFake(t *testing.T) *fakeServer {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeServer{
		listener: listener, URL: "http://" + listener.Addr().String() + "/api/v1",
		orders: map[int64]*fakeOrder{}, byClientID: map[string]map[string]any{},
		nextID: 1000, price: 38, balanceSun: 100_000_000,
		statusSequence: []string{"Created", "Pending", "ResourcesDelegated"},
	}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go f.serve(conn)
		}
	}()
	t.Cleanup(func() { listener.Close() })
	return f
}

func (f *fakeServer) addPlan(steps ...step) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.plan = append(f.plan, steps...)
}

func (f *fakeServer) seen() []seen {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]seen(nil), f.requests...)
}

func (f *fakeServer) chargeCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.charges
}

func (f *fakeServer) set(fn func(*fakeServer)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

func (f *fakeServer) posts(suffix string) []seen {
	var out []seen
	for _, r := range f.seen() {
		if r.Method == "POST" && strings.HasSuffix(strings.SplitN(r.URL, "?", 2)[0], suffix) {
			out = append(out, r)
		}
	}
	return out
}

func (f *fakeServer) statusGets() []seen {
	var out []seen
	for _, r := range f.seen() {
		if r.Method == "GET" && strings.Contains(r.URL, "/energy/order/api/") {
			out = append(out, r)
		}
	}
	return out
}

func (f *fakeServer) apiOrder(o *fakeOrder) map[string]any {
	status := o.sequence[min(o.polls, len(o.sequence)-1)]
	var delegation any
	if status == "ResourcesDelegated" {
		delegation = strings.Repeat("d", 64)
	}
	return map[string]any{
		"id": o.id, "clientOrderId": o.clientOrderID, "status": status, "receiveAddress": o.receiveAddress,
		"resourceValue": o.resourceValue, "rentDurationInHours": 1, "chargedInSun": o.chargedInSun,
		"delegationHash": delegation, "created": "2026-12-23T10:00:00.000Z", "updated": "2026-12-23T10:00:05.000Z",
		"someFutureField": "ignored by clients",
	}
}

func (f *fakeServer) createOne(address string, value int64, clientOrderID any) *fakeOrder {
	charged := value * f.price
	f.balanceSun -= charged
	f.charges++
	o := &fakeOrder{id: f.nextID, clientOrderID: clientOrderID, receiveAddress: address, resourceValue: value,
		chargedInSun: charged, sequence: append([]string(nil), f.statusSequence...)}
	f.nextID++
	f.orders[o.id] = o
	f.order = append(f.order, o.id)
	return o
}

func canonical(v any) string {
	b, _ := json.Marshal(v) // maps are written with sorted keys
	return string(b)
}

var (
	reAPIOrder   = regexp.MustCompile(`^/energy/order/api/(\d+)$`)
	reOrderHash  = regexp.MustCompile(`^/energy/order/([^/]+)$`)
	reHex64      = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)
	problemHeads = map[string]*string{"Content-Type": str("application/problem+json")}
)

func num(v any) int64 {
	f, _ := v.(float64)
	return int64(f)
}

func (f *fakeServer) route(method, rawPath string, headers map[string]string, body string) (int, any, map[string]*string) {
	u, _ := url.Parse(rawPath)
	path := strings.TrimPrefix(u.Path, "/api/v1")
	query := u.Query()
	open := path == "/energy/info" || (method == "GET" && reOrderHash.MatchString(path))
	if !open && headers["x-api-key"] != testKey {
		return 401, map[string]any{"title": "Unauthorized", "status": 401}, problemHeads
	}
	balance := float64(f.balanceSun) / 1e6
	switch {
	case method == "GET" && path == "/energy/info":
		info := map[string]any{"isSystemActive": true, "maximumEnergyAvailable": 5000000, "energyUnitPriceInSun": f.price,
			"minEnergyOrderAmount": 32000, "depositAddress": address, "serverTime": "2026-12-23T10:00:00.000Z",
			"brandNewField": map[string]any{"nested": true}}
		if query.Get("extended") == "1" {
			info["packages"] = []any{map[string]any{"transfers": 1, "energy": 65526, "amountSun": "2490000", "amountTrx": "2.49"}}
		}
		return 200, info, nil
	case method == "GET" && reAPIOrder.MatchString(path):
		id, _ := strconv.ParseInt(reAPIOrder.FindStringSubmatch(path)[1], 10, 64)
		o := f.orders[id]
		if o == nil {
			return 404, map[string]any{"title": "Not Found", "status": 404}, problemHeads
		}
		answer := f.apiOrder(o)
		o.polls++
		return 200, answer, nil
	case method == "GET" && reOrderHash.MatchString(path):
		hash := reOrderHash.FindStringSubmatch(path)[1]
		if !reHex64.MatchString(hash) {
			return 400, "Invalid deposit hash", nil
		}
		return 200, map[string]any{"depositHash": hash, "delegationHash": nil, "refundHash": nil, "status": "Pending",
			"created": "2026-12-23T10:00:00.000Z", "executed": "2026-12-23T10:00:00.000Z", "targetAddress": address,
			"depositAmount": 2.49, "energyAmount": 65526}, nil
	case method == "POST" && path == "/energy/order":
		var data map[string]any
		_ = json.Unmarshal([]byte(body), &data)
		cid, _ := data["clientOrderId"].(string)
		if existing := f.byClientID[cid]; existing != nil && cid != "" {
			if existing["canonical"] != canonical(data) {
				return 409, map[string]any{"code": "idempotency_conflict", "message": "The same clientOrderId with another body"}, nil
			}
			o := f.orders[existing["id"].(int64)]
			return 200, map[string]any{"id": o.id, "status": f.apiOrder(o)["status"], "chargedInSun": o.chargedInSun, "priceInSun": f.price, "balance": balance}, nil
		}
		if expected, ok := data["expectedPrice"]; ok && num(expected) != f.price {
			return 409, map[string]any{"code": "price_changed", "message": "The price changed", "energyUnitPriceInSun": f.price}, nil
		}
		if num(data["resourceValue"])*f.price > f.balanceSun {
			return 400, map[string]any{"code": "insufficient_balance", "message": "Insufficient balance"}, nil
		}
		o := f.createOne(data["receiveAddress"].(string), num(data["resourceValue"]), data["clientOrderId"])
		if cid != "" {
			f.byClientID[cid] = map[string]any{"id": o.id, "canonical": canonical(data)}
		}
		return 200, map[string]any{"id": o.id, "status": "Created", "chargedInSun": o.chargedInSun, "priceInSun": f.price, "balance": float64(f.balanceSun) / 1e6}, nil
	case method == "POST" && path == "/energy/orders":
		var data map[string]any
		_ = json.Unmarshal([]byte(body), &data)
		key := "batch:" + data["clientOrderId"].(string)
		if existing := f.byClientID[key]; existing != nil {
			if existing["canonical"] != canonical(data) {
				return 409, map[string]any{"code": "idempotency_conflict", "message": "conflict"}, nil
			}
			var orders []any
			for _, id := range existing["ids"].([]int64) {
				orders = append(orders, f.apiOrder(f.orders[id]))
			}
			return 200, map[string]any{"orders": orders, "chargedInSun": existing["charged"], "priceInSun": f.price, "balance": balance,
				"balanceSun": strconv.FormatInt(f.balanceSun, 10), "replayed": true}, nil
		}
		var ids []int64
		var orders []any
		var charged int64
		for _, raw := range data["items"].([]any) {
			item := raw.(map[string]any)
			value := num(item["resourceValue"])
			if value == 0 {
				value = num(item["transfers"]) * 65526
			}
			o := f.createOne(item["receiveAddress"].(string), value, data["clientOrderId"])
			ids = append(ids, o.id)
			charged += o.chargedInSun
			orders = append(orders, f.apiOrder(o))
		}
		f.byClientID[key] = map[string]any{"ids": ids, "canonical": canonical(data), "charged": charged}
		return 200, map[string]any{"orders": orders, "chargedInSun": charged, "priceInSun": f.price, "balance": float64(f.balanceSun) / 1e6,
			"balanceSun": strconv.FormatInt(f.balanceSun, 10), "replayed": false}, nil
	case method == "POST" && path == "/energy/quote":
		var data map[string]any
		_ = json.Unmarshal([]byte(body), &data)
		var items []any
		var total int64
		for _, raw := range data["items"].([]any) {
			item := raw.(map[string]any)
			value := num(item["resourceValue"])
			if value == 0 {
				value = num(item["transfers"]) * 65526
			}
			total += value * f.price
			items = append(items, map[string]any{"receiveAddress": item["receiveAddress"], "resourceValue": value, "transfers": item["transfers"], "chargedInSun": value * f.price})
		}
		return 200, map[string]any{"items": items, "chargedInSun": total, "priceInSun": f.price}, nil
	case method == "GET" && path == "/energy/orders":
		page, limit := int64(1), int64(50)
		if v := query.Get("page"); v != "" {
			page, _ = strconv.ParseInt(v, 10, 64)
		}
		if v := query.Get("limit"); v != "" {
			limit, _ = strconv.ParseInt(v, 10, 64)
		}
		var all []any
		for i := len(f.order) - 1; i >= 0; i-- {
			all = append(all, f.apiOrder(f.orders[f.order[i]]))
		}
		from, to := min((page-1)*limit, int64(len(all))), min(page*limit, int64(len(all)))
		return 200, map[string]any{"orders": append([]any{}, all[from:to]...), "page": page, "limit": limit, "hasMore": int64(len(all)) > page*limit}, nil
	}
	recharge := map[string]any{"address": address, "ready": true, "nextChangeAllowedAt": "9999-12-31T23:59:59Z"}
	switch {
	case method == "GET" && path == "/account/info":
		return 200, map[string]any{"balance": balance, "energyUnitPriceInSun": f.price, "rechargeAddress": recharge}, nil
	case method == "GET" && path == "/account/balance":
		return 200, map[string]any{"balance": balance}, nil
	case method == "GET" && path == "/account/recharge-address":
		return 200, recharge, nil
	}
	return 404, map[string]any{"title": "Not Found", "status": 404}, problemHeads
}

func (f *fakeServer) serve(conn net.Conn) {
	defer conn.Close()
	reader := bufio.NewReader(conn)
	line, err := reader.ReadString('\n')
	if err != nil {
		return
	}
	parts := strings.Fields(line)
	if len(parts) < 2 {
		return
	}
	method, rawURL := parts[0], parts[1]
	headers := map[string]string{}
	for {
		h, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		h = strings.TrimRight(h, "\r\n")
		if h == "" {
			break
		}
		name, value, _ := strings.Cut(h, ":")
		headers[strings.ToLower(strings.TrimSpace(name))] = strings.TrimSpace(value)
	}
	length, _ := strconv.Atoi(headers["content-length"])
	raw := make([]byte, length)
	if _, err := io.ReadFull(reader, raw); err != nil {
		return
	}
	body := string(raw)

	f.mu.Lock()
	f.requests = append(f.requests, seen{Method: method, URL: rawURL, Headers: headers, Body: body, At: time.Now()})
	path := strings.TrimPrefix(strings.SplitN(rawURL, "?", 2)[0], "/api/v1")
	var plan *step
	for i, p := range f.plan {
		matches := p.Path == path || (strings.HasSuffix(p.Path, "*") && strings.HasPrefix(path, strings.TrimSuffix(p.Path, "*")))
		if p.Method == method && matches {
			s := p
			plan = &s
			f.plan = append(f.plan[:i:i], f.plan[i+1:]...)
			break
		}
	}
	if plan != nil && plan.Drop {
		f.mu.Unlock()
		return
	}
	var status int
	var payload any
	extra := map[string]*string{}
	if plan != nil && plan.Status != 0 {
		status, payload = plan.Status, plan.JSON
		if plan.Text != nil {
			payload = *plan.Text
		}
		for k, v := range plan.Headers {
			extra[k] = v
		}
	} else {
		var routeHeaders map[string]*string
		status, payload, routeHeaders = f.route(method, rawURL, headers, body)
		for k, v := range routeHeaders {
			extra[k] = v
		}
		if plan != nil {
			for k, v := range plan.Headers {
				extra[k] = v
			}
		}
	}
	if plan != nil && plan.DropAfterAccept {
		f.mu.Unlock()
		time.Sleep(plan.Delay)
		return
	}
	key := headers["x-api-key"]
	if object, ok := payload.(map[string]any); ok && status >= 400 && (f.leakKey || f.echoKey) {
		copied := map[string]any{}
		for k, v := range object {
			copied[k] = v
		}
		copied["message"] = "bad key " + key
		if f.echoKey {
			copied["code"] = "code-" + key
			copied["requestId"] = "body-" + key
			copied["field"] = []any{key}
			if v, set := extra["X-Request-Id"]; !set || v != nil {
				extra["X-Request-Id"] = str("hdr-" + key)
			}
		}
		payload = copied
	}
	number := len(f.requests)
	f.mu.Unlock()
	if plan != nil {
		time.Sleep(plan.Delay)
	}

	var out []byte
	contentType := "application/json"
	if text, ok := payload.(string); ok {
		out, contentType = []byte(text), "text/plain"
	} else if payload == nil {
		out = []byte("null")
	} else {
		out, _ = json.Marshal(payload)
	}
	if v, ok := extra["Content-Type"]; ok {
		if v != nil {
			contentType = *v
		}
		delete(extra, "Content-Type")
	}
	var head strings.Builder
	fmt.Fprintf(&head, "HTTP/1.1 %d Status\r\nContent-Type: %s\r\n", status, contentType)
	requestID, set := extra["X-Request-Id"]
	if !set {
		requestID = str(fmt.Sprintf("req-%d", number))
	}
	delete(extra, "X-Request-Id")
	if requestID != nil {
		fmt.Fprintf(&head, "X-Request-Id: %s\r\n", *requestID)
	}
	names := make([]string, 0, len(extra))
	for k := range extra {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		if extra[k] != nil {
			fmt.Fprintf(&head, "%s: %s\r\n", k, *extra[k])
		}
	}
	fmt.Fprintf(&head, "Content-Length: %d\r\nConnection: close\r\n\r\n", len(out))
	if _, err := conn.Write([]byte(head.String())); err != nil {
		return
	}
	switch {
	case plan != nil && plan.PartialBody:
		_, _ = conn.Write(out[:len(out)/2])
		time.Sleep(20 * time.Millisecond)
	case plan != nil && plan.SlowBody > 0:
		_, _ = conn.Write(out[:len(out)/2])
		time.Sleep(plan.SlowBody)
		_, _ = conn.Write(out[len(out)/2:])
	default:
		_, _ = conn.Write(out)
	}
}
