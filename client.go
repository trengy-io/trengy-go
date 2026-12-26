// Package trengy is the official Go client for the Trengy API: TRON Energy for USDT transfers.
//
// API guide: https://trengy.io/developers
package trengy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
	"unicode/utf8"
)

// Version of this library.
const Version = "0.1.0"

// DefaultBaseURL is the address of the API.
const DefaultBaseURL = "https://trengy.io/api/v1"

// APIOrderFinalStatuses are the final statuses of an order bought from the balance.
var APIOrderFinalStatuses = []string{"ResourcesDelegated", "Refunded"}

// DepositOrderFinalStatuses are the final statuses of an order bought by a TRX transfer.
var DepositOrderFinalStatuses = []string{"ResourcesDelegated", "Refunded", "AmountNotMatched", "RecipientNotActivated", "Failed"}

// OrderKind tells IsFinalStatus which kind of order a status belongs to.
type OrderKind int

const (
	// KindAPI is an order bought from the balance.
	KindAPI OrderKind = iota
	// KindDeposit is an order bought by a TRX transfer.
	KindDeposit
)

// IsFinalStatus tells whether a status is final. Unknown statuses are never final.
func IsFinalStatus(status string, kind OrderKind) bool {
	list := APIOrderFinalStatuses
	if kind == KindDeposit {
		list = DepositOrderFinalStatuses
	}
	for _, s := range list {
		if s == status {
			return true
		}
	}
	return false
}

var (
	depositHashPattern = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)
	apiKeyPattern      = regexp.MustCompile(`^[\x21-\x7e]+$`)
)

// purchaseRefusals are the refusals of a purchase (POST /energy/order and /energy/orders) the contract
// documents, so the attempt charged nothing: nil - by the HTTP status alone; a list - only an
// application/json body with one of these codes for this status. 400 is also a validation problem:
// application/problem+json with no code, whose "errors" is a non-empty object of string arrays.
// Anything else may have been charged. The same table is in trengy-python, trengy-js and trengy-php.
var purchaseRefusals = map[int][]string{
	400: {"insufficient_balance", "invalid_address", "receiver_not_activated", "invalid_resource_value", "invalid_rent_duration", "invalid_client_order_id", "key_daily_limit", "invalid_request"},
	401: nil,
	403: {"forbidden", "recipient_not_allowed"},
	409: {"idempotency_conflict", "price_changed"},
	429: {"rate_limited"},
	503: {"system_inactive", "check_unavailable"},
}

const (
	minResourceValue = 32000
	minKeyLength     = 16
	// maxSafeInt is the largest whole number every SDK reads exactly (2^53 - 1, as in JavaScript).
	maxSafeInt = 1<<53 - 1
)

// LogEvent is given to the logger for every answer, repeat and connection failure. It never contains the key.
type LogEvent struct {
	// Event is "response", "retry" or "connection_error".
	Event   string
	Method  string
	Path    string
	Attempt int
	// Status is the HTTP status; 0 when there was no answer.
	Status    int
	Code      string
	RequestID string
	// Delay is the pause before a repeat ("retry" events).
	Delay time.Duration
	// Message describes a connection failure.
	Message string
}

// Option sets an option of New.
type Option func(*settings)

type settings struct {
	apiKey        string
	apiKeySet     bool
	baseURL       string
	timeout       time.Duration
	maxRetries    int
	maxRetryDelay time.Duration
	logger        func(LogEvent)
}

// WithAPIKey sets the API key. Without it the TRENGY_API_KEY environment variable is used, but only with the
// default https://trengy.io address: for another base URL pass the key here. Open methods work without a key.
func WithAPIKey(key string) Option { return func(s *settings) { s.apiKey, s.apiKeySet = key, true } }

// WithBaseURL sets the API address. Defaults to https://trengy.io/api/v1. Only https, except for localhost.
func WithBaseURL(baseURL string) Option { return func(s *settings) { s.baseURL = baseURL } }

// WithTimeout sets the longest time of one HTTP request, answer included. Default 20 s.
func WithTimeout(d time.Duration) Option { return func(s *settings) { s.timeout = d } }

// WithMaxRetries sets the number of automatic repeats after a connection failure, 429 or 503: 0 to 10, default 2.
func WithMaxRetries(n int) Option { return func(s *settings) { s.maxRetries = n } }

// WithMaxRetryDelay sets the longest pause before a repeat; a longer Retry-After is returned as an error. Default 60 s.
func WithMaxRetryDelay(d time.Duration) Option { return func(s *settings) { s.maxRetryDelay = d } }

// WithLogger sets a function called for every answer, repeat and connection failure. Events never contain the key.
func WithLogger(logger func(LogEvent)) Option { return func(s *settings) { s.logger = logger } }

// Client of the Trengy API. It is safe for concurrent use. Printing it never shows the key.
type Client struct {
	key           *secret
	keyIgnored    bool
	baseURL       string
	timeout       time.Duration
	maxRetries    int
	maxRetryDelay time.Duration
	logger        func(LogEvent)
	http          *http.Client
}

// New creates a client. Wrong options return an error that matches ErrInvalidArgument.
func New(options ...Option) (*Client, error) {
	s := settings{baseURL: DefaultBaseURL, timeout: 20 * time.Second, maxRetries: 2, maxRetryDelay: 60 * time.Second}
	for _, option := range options {
		option(&s)
	}
	baseURL := strings.TrimRight(s.baseURL, "/")
	parsed, err := url.Parse(baseURL)
	if err != nil {
		return nil, argumentError("base URL is not a valid URL")
	}
	loopback := isLoopback(parsed.Hostname())
	if !(parsed.Scheme == "https" || (parsed.Scheme == "http" && loopback)) {
		return nil, argumentError("base URL must use https (plain http is allowed only for localhost)")
	}
	if parsed.Hostname() == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" || strings.Contains(baseURL, "#") {
		return nil, argumentError("base URL must not contain credentials, a query or a fragment")
	}

	// The key from the environment belongs to trengy.io: it is never sent to another address.
	key, keyIgnored := s.apiKey, false
	if !s.apiKeySet {
		key = os.Getenv("TRENGY_API_KEY")
		if key != "" && !isDefaultOrigin(parsed) {
			key, keyIgnored = "", true
		}
	}
	if key != "" && !apiKeyPattern.MatchString(key) {
		return nil, argumentError("API key must be a single line of visible ASCII characters (the key is not shown here)")
	}
	if key != "" && len(key) < minKeyLength {
		return nil, argumentError(fmt.Sprintf("API key is too short: a Trengy key has at least %d characters (the key is not shown here)", minKeyLength))
	}
	if s.timeout <= 0 {
		return nil, argumentError("timeout must be more than 0")
	}
	if s.maxRetries < 0 || s.maxRetries > 10 {
		return nil, argumentError("max retries must be a whole number from 0 to 10")
	}
	if s.maxRetryDelay < 0 {
		return nil, argumentError("max retry delay must be at least 0")
	}

	transport := &http.Transport{
		Proxy:             http.ProxyFromEnvironment,
		DialContext:       (&net.Dialer{Timeout: 30 * time.Second}).DialContext,
		DisableKeepAlives: true,
	}
	if loopback {
		transport.Proxy = nil
	}
	client := &http.Client{
		Transport: transport,
		// Never follow a redirect: the key must not go to another address.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return &Client{
		key:           &secret{key},
		keyIgnored:    keyIgnored,
		baseURL:       baseURL,
		timeout:       s.timeout,
		maxRetries:    s.maxRetries,
		maxRetryDelay: s.maxRetryDelay,
		logger:        s.logger,
		http:          client,
	}, nil
}

func isLoopback(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

func isDefaultOrigin(u *url.URL) bool {
	return u.Scheme == "https" && u.Hostname() == "trengy.io" && (u.Port() == "" || u.Port() == "443")
}

// secret holds the key behind a pointer: fmt prints a nested pointer as an address, never the key.
type secret struct{ value string }

func (c *Client) apiKey() string {
	if c.key == nil {
		return ""
	}
	return c.key.value
}

// HasAPIKey tells whether the client has an API key. The key itself is never exposed.
func (c *Client) HasAPIKey() bool { return c.apiKey() != "" }

// BaseURL is the API address.
func (c *Client) BaseURL() string { return c.baseURL }

// String describes the client without the key.
func (c Client) String() string {
	return fmt.Sprintf("trengy.Client(base_url=%q, has_api_key=%t)", c.baseURL, c.HasAPIKey())
}

// Format prints String for every verb, so fmt never shows the key.
func (c Client) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, c.String()) }

// GoString describes the client without the key.
func (c Client) GoString() string { return c.String() }

// ---- Open methods ----

// EnergyInfoOptions are the options of GetEnergyInfo.
type EnergyInfoOptions struct {
	// Extended asks for the Trengy fields (?extended=1).
	Extended bool
}

// GetEnergyInfo is GET /energy/info: price, minimum, available Energy, address for buying by a TRX transfer.
// opts may be nil.
func (c *Client) GetEnergyInfo(ctx context.Context, opts *EnergyInfoOptions) (*EnergyInfo, error) {
	var query url.Values
	if opts != nil && opts.Extended {
		query = url.Values{"extended": {"1"}}
	}
	return read[EnergyInfo](c, ctx, "GET", "/energy/info", requestOptions{auth: false, query: query})
}

// GetDepositOrder is GET /energy/order/{depositHash}: status of a purchase made by a TRX transfer.
func (c *Client) GetDepositOrder(ctx context.Context, depositHash string) (*DepositOrder, error) {
	if !depositHashPattern.MatchString(depositHash) {
		return nil, argumentError("deposit hash must be 64 hexadecimal characters")
	}
	return read[DepositOrder](c, ctx, "GET", "/energy/order/"+strings.ToLower(depositHash), requestOptions{auth: false})
}

// ---- Keyed methods ----

// CreateOrderRequest is a purchase for one address.
type CreateOrderRequest struct {
	// ReceiveAddress is the TRON address that gets the Energy.
	ReceiveAddress string
	// ResourceValue is the amount of Energy, at least 32000.
	ResourceValue int64
	// ClientOrderID is your own unique order number: required, 1 to 64 characters (UTF-16 code units).
	// A repeat with the same ClientOrderID returns the same order and does not charge again.
	ClientOrderID string
	// ExpectedPrice, SUN per unit: refuse if the price changed. Zero means not sent.
	ExpectedPrice int64
}

// CreateOrdersRequest is a purchase for up to 20 addresses, all or none.
type CreateOrdersRequest struct {
	Items         []BatchItem
	ClientOrderID string
	ExpectedPrice int64
}

// QuoteRequest is the price of a purchase without buying.
type QuoteRequest struct {
	Items []BatchItem
}

type orderBody struct {
	ReceiveAddress      string `json:"receiveAddress"`
	ResourceValue       int64  `json:"resourceValue"`
	RentDurationInHours int    `json:"rentDurationInHours"`
	ClientOrderID       string `json:"clientOrderId"`
	ExpectedPrice       int64  `json:"expectedPrice,omitempty"`
}

type batchBody struct {
	Items               []BatchItem `json:"items"`
	RentDurationInHours int         `json:"rentDurationInHours"`
	ClientOrderID       string      `json:"clientOrderId,omitempty"`
	ExpectedPrice       int64       `json:"expectedPrice,omitempty"`
}

// CreateOrder is POST /energy/order: buys Energy from the balance. Spends money.
//
// Repeats after a connection failure, 429 or 503 send the same body with the same ClientOrderID, so the
// order is never charged twice. Returns *PurchaseOutcomeUnknownError when the outcome is not known.
func (c *Client) CreateOrder(ctx context.Context, req CreateOrderRequest) (*CreateOrderResponse, error) {
	body, err := c.orderBody(req)
	if err != nil {
		return nil, err
	}
	confirmed, err := c.request(ctx, "POST", "/energy/order", requestOptions{auth: true, body: body, purchase: true, clientOrderID: req.ClientOrderID, confirms: confirmsOrder})
	if err != nil {
		return nil, err
	}
	return confirmation[CreateOrderResponse](c, req.ClientOrderID, confirmed)
}

func (c *Client) orderBody(req CreateOrderRequest) (orderBody, error) {
	if err := c.checkClientOrderID(req.ClientOrderID); err != nil {
		return orderBody{}, err
	}
	if req.ReceiveAddress == "" {
		return orderBody{}, argumentError("ReceiveAddress is required: a TRON address")
	}
	if err := requireInt("ResourceValue", req.ResourceValue, minResourceValue, 0); err != nil {
		return orderBody{}, err
	}
	if req.ExpectedPrice != 0 {
		if err := requireInt("ExpectedPrice", req.ExpectedPrice, 1, 0); err != nil {
			return orderBody{}, err
		}
	}
	return orderBody{req.ReceiveAddress, req.ResourceValue, 1, req.ClientOrderID, req.ExpectedPrice}, nil
}

// CreateOrders is POST /energy/orders: up to 20 recipients in one purchase, all or none. Spends money.
func (c *Client) CreateOrders(ctx context.Context, req CreateOrdersRequest) (*OrdersResponse, error) {
	if err := c.checkClientOrderID(req.ClientOrderID); err != nil {
		return nil, err
	}
	items, err := requireItems(req.Items)
	if err != nil {
		return nil, err
	}
	if req.ExpectedPrice != 0 {
		if err := requireInt("ExpectedPrice", req.ExpectedPrice, 1, 0); err != nil {
			return nil, err
		}
	}
	body := batchBody{items, 1, req.ClientOrderID, req.ExpectedPrice}
	confirmed, err := c.request(ctx, "POST", "/energy/orders", requestOptions{auth: true, body: body, purchase: true, clientOrderID: req.ClientOrderID, confirms: confirmsBatch(len(items))})
	if err != nil {
		return nil, err
	}
	return confirmation[OrdersResponse](c, req.ClientOrderID, confirmed)
}

// Quote is POST /energy/quote: price of a purchase without buying.
func (c *Client) Quote(ctx context.Context, req QuoteRequest) (*QuoteResponse, error) {
	items, err := requireItems(req.Items)
	if err != nil {
		return nil, err
	}
	return read[QuoteResponse](c, ctx, "POST", "/energy/quote", requestOptions{auth: true, body: batchBody{Items: items, RentDurationInHours: 1}})
}

// GetOrder is GET /energy/order/api/{id}: status of an order bought from the balance.
func (c *Client) GetOrder(ctx context.Context, id int64) (*APIOrder, error) {
	if err := requireInt("order id", id, 1, 0); err != nil {
		return nil, err
	}
	return read[APIOrder](c, ctx, "GET", fmt.Sprintf("/energy/order/api/%d", id), requestOptions{auth: true})
}

// ListOrdersOptions are the options of ListOrders; zero means not given.
type ListOrdersOptions struct {
	Page int64
	// Limit is 1 to 100.
	Limit int64
}

// ListOrders is GET /energy/orders: history of API orders, newest first. opts may be nil.
func (c *Client) ListOrders(ctx context.Context, opts *ListOrdersOptions) (*OrdersPage, error) {
	var query url.Values
	if opts != nil {
		query = url.Values{}
		if opts.Page != 0 {
			if err := requireInt("Page", opts.Page, 1, 0); err != nil {
				return nil, err
			}
			query.Set("page", strconv.FormatInt(opts.Page, 10))
		}
		if opts.Limit != 0 {
			if err := requireInt("Limit", opts.Limit, 1, 100); err != nil {
				return nil, err
			}
			query.Set("limit", strconv.FormatInt(opts.Limit, 10))
		}
	}
	return read[OrdersPage](c, ctx, "GET", "/energy/orders", requestOptions{auth: true, query: query})
}

// GetAccountInfo is GET /account/info: balance, price and top-up address.
func (c *Client) GetAccountInfo(ctx context.Context) (*AccountInfo, error) {
	return read[AccountInfo](c, ctx, "GET", "/account/info", requestOptions{auth: true})
}

// GetBalance is GET /account/balance: balance, TRX.
func (c *Client) GetBalance(ctx context.Context) (*AccountBalance, error) {
	return read[AccountBalance](c, ctx, "GET", "/account/balance", requestOptions{auth: true})
}

// GetRechargeAddress is GET /account/recharge-address: your permanent top-up address.
func (c *Client) GetRechargeAddress(ctx context.Context) (*RechargeAddress, error) {
	return read[RechargeAddress](c, ctx, "GET", "/account/recharge-address", requestOptions{auth: true})
}

// WaitOptions are the options of WaitForOrder and BuyAndWait. Zero Timeout and PollInterval mean the defaults.
type WaitOptions struct {
	// Timeout bounds the whole waiting (every status request and every pause). Default 300 s.
	Timeout time.Duration
	// PollInterval is the pause between status requests. Default 3 s.
	PollInterval time.Duration
	// ClientOrderID is put into the errors of WaitForOrder; BuyAndWait uses the one of its request.
	ClientOrderID string
}

func (o *WaitOptions) resolve() (time.Duration, time.Duration, error) {
	timeout, poll := 300*time.Second, 3*time.Second
	if o != nil {
		if o.Timeout < 0 || o.PollInterval < 0 {
			return 0, 0, argumentError("Timeout and PollInterval must be at least 0")
		}
		if o.Timeout > 0 {
			timeout = o.Timeout
		}
		if o.PollInterval > 0 {
			poll = o.PollInterval
		}
	}
	return timeout, poll, nil
}

// WaitForOrder polls GET /energy/order/api/{id} until ResourcesDelegated or Refunded. opts may be nil.
//
// Timeout bounds the whole waiting: every status request and every pause; an answer that comes after the
// deadline is not used. When it runs out, or ctx ends: *WaitTimeoutError (with the order number), which is
// not "not bought". When a status request fails with an error that waiting does not fix, or answers about
// another order: *OrderCheckFailedError (with the order number).
func (c *Client) WaitForOrder(ctx context.Context, id int64, opts *WaitOptions) (*APIOrder, error) {
	if err := requireInt("order id", id, 1, 0); err != nil {
		return nil, err
	}
	timeout, poll, err := opts.resolve()
	if err != nil {
		return nil, err
	}
	clientOrderID := ""
	if opts != nil {
		clientOrderID = opts.ClientOrderID
	}
	if c.apiKey() != "" && strings.Contains(clientOrderID, c.apiKey()) {
		return nil, argumentError("ClientOrderID must not contain the API key")
	}
	return c.wait(ctx, id, timeout, poll, clientOrderID)
}

// BuyAndWait buys from the balance and waits for the final status. opts may be nil.
//
// Returns the order in ResourcesDelegated (delivered) or Refunded (not delivered, money back on the
// balance): check result.Status(). When the purchase answer already has a final status (a repeat of a
// finished order), it is returned without a status request. Timeout counts from the moment the purchase is
// accepted; the purchase request itself is bounded by the client timeout and max retries. Timeout and
// PollInterval are checked before the purchase is sent.
func (c *Client) BuyAndWait(ctx context.Context, req CreateOrderRequest, opts *WaitOptions) (*BuyAndWaitResult, error) {
	timeout, poll, err := opts.resolve()
	if err != nil {
		return nil, err
	}
	accepted, err := c.CreateOrder(ctx, req)
	if err != nil {
		return nil, err
	}
	if IsFinalStatus(accepted.Status, KindAPI) {
		return &BuyAndWaitResult{Accepted: accepted}, nil
	}
	order, err := c.wait(ctx, accepted.ID, timeout, poll, req.ClientOrderID)
	if err != nil {
		return nil, err
	}
	return &BuyAndWaitResult{Order: order, Accepted: accepted}, nil
}

func (c *Client) wait(ctx context.Context, id int64, timeout, poll time.Duration, clientOrderID string) (*APIOrder, error) {
	deadline := time.Now().Add(timeout)
	lastStatus := ""
	timedOut := func() error {
		last := lastStatus
		if last == "" {
			last = "unknown"
		}
		return &WaitTimeoutError{
			Message: fmt.Sprintf("Order %d was accepted but has no final status after %d s (last status: %s). It is not \"not bought\": "+
				"check it later with GetOrder(%d) and do not buy again with a new ClientOrderID.", id, int64(math.Round(timeout.Seconds())), last, id),
			OrderID: id, ClientOrderID: clientOrderID, LastStatus: lastStatus,
		}
	}
	checkFailed := func(reason string, cause error) error {
		return &OrderCheckFailedError{
			Message: fmt.Sprintf("Order %d was accepted, but checking its status failed: %s It is not \"not bought\": check it with "+
				"GetOrder(%d) or ListOrders and do not buy again with a new ClientOrderID.", id, reason, id),
			OrderID: id, ClientOrderID: clientOrderID, LastStatus: lastStatus, Cause: cause,
		}
	}
	path := fmt.Sprintf("/energy/order/api/%d", id)
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 || ctx.Err() != nil {
			return nil, timedOut()
		}
		pause := poll
		// One attempt per poll, cut at the deadline: the loop itself repeats and waits.
		status, err := c.request(ctx, "GET", path, requestOptions{auth: true, maxRetries: ptr(0), timeout: min(c.timeout, remaining)})
		if err != nil {
			var connection *APIConnectionError
			var api *APIError
			switch {
			case ctx.Err() != nil:
				return nil, timedOut()
			case errors.As(err, &connection):
			case errors.As(err, &api) && (api.Status == 429 || api.Status >= 500 || api.Status == 200):
				// Never ask again before the server allows it.
				if api.RetryAfter != nil {
					pause = max(pause, time.Duration(*api.RetryAfter)*time.Second)
				}
			default:
				return nil, checkFailed(err.Error(), err)
			}
		} else {
			// An answer that came after the deadline is not used.
			if !time.Now().Before(deadline) {
				return nil, timedOut()
			}
			// The status belongs to this order only when the answer names this order.
			object, _ := status.parsed.(map[string]any)
			if got, ok := whole(object["id"], 1); object == nil || !ok || got != id {
				return nil, checkFailed(fmt.Sprintf("the status answer is not about order %d.", id), nil)
			}
			if value, ok := object["status"].(string); ok {
				lastStatus = c.redact(value)
				if IsFinalStatus(value, KindAPI) {
					order, err := decodeAnswer[APIOrder](object)
					if err != nil {
						return nil, checkFailed(fmt.Sprintf("the status answer of order %d could not be read.", id), nil)
					}
					return order, nil
				}
			}
		}
		if pause >= time.Until(deadline) {
			return nil, timedOut()
		}
		if sleep(ctx, pause) != nil {
			return nil, timedOut()
		}
	}
}

func ptr[T any](v T) *T { return &v }

// ---- Argument checks ----

func (c *Client) checkClientOrderID(value string) error {
	// Length in UTF-16 code units: never less than the number of characters, so it fits either way of counting.
	n := len(utf16.Encode([]rune(value)))
	if !utf8.ValidString(value) || n < 1 || n > 64 {
		return argumentError("ClientOrderID is required: a string of 1 to 64 characters (UTF-16 code units), unique in your " +
			"account. A repeat with the same ClientOrderID returns the same order and does not charge again.")
	}
	if c.apiKey() != "" && strings.Contains(value, c.apiKey()) {
		return argumentError("ClientOrderID must not contain the API key")
	}
	return nil
}

func requireInt(name string, value, minimum, maximum int64) error {
	if value < minimum || (maximum != 0 && value > maximum) {
		upto := ""
		if maximum != 0 {
			upto = fmt.Sprintf(" to %d", maximum)
		}
		return argumentError(fmt.Sprintf("%s must be a whole number from %d%s", name, minimum, upto))
	}
	return nil
}

// requireItems: 1 to 20 items, each with an address and exactly one of ResourceValue and Transfers, the same one for all.
func requireItems(items []BatchItem) ([]BatchItem, error) {
	if len(items) < 1 || len(items) > 20 {
		return nil, argumentError("Items must be a list of 1 to 20 recipients")
	}
	for i, item := range items {
		if item.ReceiveAddress == "" {
			return nil, argumentError(fmt.Sprintf("Items[%d].ReceiveAddress is required: a TRON address", i))
		}
		if (item.ResourceValue == 0) == (item.Transfers == 0) {
			return nil, argumentError(fmt.Sprintf("Items[%d] needs exactly one of ResourceValue and Transfers", i))
		}
		if item.ResourceValue != 0 {
			if err := requireInt(fmt.Sprintf("Items[%d].ResourceValue", i), item.ResourceValue, minResourceValue, 0); err != nil {
				return nil, err
			}
		}
		if item.Transfers != 0 {
			if err := requireInt(fmt.Sprintf("Items[%d].Transfers", i), item.Transfers, 1, 30); err != nil {
				return nil, err
			}
		}
		if (item.Transfers != 0) != (items[0].Transfers != 0) {
			return nil, argumentError("use Transfers for every item or ResourceValue for every item")
		}
	}
	return append([]BatchItem(nil), items...), nil
}

// ---- Answers ----

// whole is a whole number of an answer within the safe range: 17 and 17.0 are 17. Answers keep their numbers
// as json.Number, read exactly: 9007199254740993 is never taken for 9007199254740992.
func whole(value any, minimum int64) (int64, bool) {
	var n int64
	switch v := value.(type) {
	case json.Number:
		text, ok := integerText(string(v))
		if !ok {
			return 0, false
		}
		parsed, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			return 0, false
		}
		n = parsed
	case float64:
		if math.IsInf(v, 0) || math.IsNaN(v) || v != math.Trunc(v) || v < -maxSafeInt || v > maxSafeInt {
			return 0, false
		}
		n = int64(v)
	default:
		return 0, false
	}
	if n < minimum || n > maxSafeInt {
		return 0, false
	}
	return n, true
}

// integerText is the plain decimal form of a JSON number that is a whole number ("17.0" and "1.7e1" are "17"),
// worked out on the digits, never through float64. ok is false for a fraction, a malformed number or an
// exponent so large that the number cannot be a whole number of an answer.
func integerText(literal string) (string, bool) {
	sign := ""
	s := literal
	if strings.HasPrefix(s, "-") {
		sign, s = "-", s[1:]
	}
	mantissa, exponent := s, 0
	if i := strings.IndexAny(s, "eE"); i >= 0 {
		e, err := strconv.Atoi(strings.TrimPrefix(s[i+1:], "+"))
		if err != nil || e > 400 || e < -400 {
			return "", false
		}
		mantissa, exponent = s[:i], e
	}
	intPart, fracPart := mantissa, ""
	if i := strings.IndexByte(mantissa, '.'); i >= 0 {
		intPart, fracPart = mantissa[:i], mantissa[i+1:]
	}
	if intPart == "" || strings.Trim(intPart+fracPart, "0123456789") != "" {
		return "", false
	}
	digits := intPart + fracPart
	shift := exponent - len(fracPart)
	if shift >= 0 {
		digits += strings.Repeat("0", shift)
	} else {
		if -shift > len(digits) {
			digits = strings.Repeat("0", -shift-len(digits)) + digits
		}
		cut := len(digits) + shift
		if strings.Trim(digits[cut:], "0") != "" {
			return "", false
		}
		digits = digits[:cut]
	}
	digits = strings.TrimLeft(digits, "0")
	if digits == "" {
		return "0", true
	}
	return sign + digits, true
}

// decodeJSON reads one JSON value like json.Unmarshal, but numbers become json.Number with their exact text.
func decodeJSON(data []byte, value any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(value); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return errors.New("trengy: unexpected data after the JSON value")
	}
	return nil
}

// wholeNumbers is a deep copy where every json.Number that is a whole number is written plainly
// ("17.0" becomes "17"), so it fits an integer field; other numbers keep their text.
func wholeNumbers(value any) any {
	switch v := value.(type) {
	case json.Number:
		if text, ok := integerText(string(v)); ok {
			return json.Number(text)
		}
		return v
	case map[string]any:
		copied := make(map[string]any, len(v))
		for k, item := range v {
			copied[k] = wholeNumbers(item)
		}
		return copied
	case []any:
		copied := make([]any, len(v))
		for i, item := range v {
			copied[i] = wholeNumbers(item)
		}
		return copied
	}
	return value
}

func mediaType(header string) string {
	return strings.ToLower(strings.TrimSpace(strings.SplitN(header, ";", 2)[0]))
}

// isValidationErrors: "errors" of a validation problem, a non-empty object whose every value is an array of strings.
func isValidationErrors(value any) bool {
	object, ok := value.(map[string]any)
	if !ok || len(object) == 0 {
		return false
	}
	for _, items := range object {
		list, ok := items.([]any)
		if !ok {
			return false
		}
		for _, item := range list {
			if _, ok := item.(string); !ok {
				return false
			}
		}
	}
	return true
}

// isDocumentedRefusal tells whether an answer to a purchase is a refusal the contract documents, by status,
// code and form together (see purchaseRefusals): then the attempt charged nothing.
func isDocumentedRefusal(status int, mediaType string, object map[string]any, code *string) bool {
	allowed, known := purchaseRefusals[status]
	if !known {
		return false
	}
	if allowed == nil {
		return true
	}
	if object == nil {
		return false
	}
	if mediaType == "application/json" {
		if code == nil {
			return false
		}
		for _, c := range allowed {
			if c == *code {
				return true
			}
		}
		return false
	}
	_, hasCode := object["code"]
	return status == 400 && mediaType == "application/problem+json" && !hasCode && isValidationErrors(object["errors"])
}

// orderSummary is an order of an answer with its whole id, or nil when it has no valid id and status.
func orderSummary(value any) map[string]any {
	object, ok := value.(map[string]any)
	if !ok {
		return nil
	}
	if _, ok := object["status"].(string); !ok {
		return nil
	}
	id, ok := whole(object["id"], 1)
	if !ok {
		return nil
	}
	copied := make(map[string]any, len(object))
	for k, v := range object {
		copied[k] = v
	}
	copied["id"] = json.Number(strconv.FormatInt(id, 10))
	return copied
}

type confirmFunc func(any) map[string]any

// confirmsOrder: the answer of POST /energy/order when it is a readable confirmation of an accepted order.
func confirmsOrder(data any) map[string]any {
	order := orderSummary(data)
	if order == nil {
		return nil
	}
	if _, ok := whole(order["chargedInSun"], 0); !ok {
		return nil
	}
	return order
}

// confirmsBatch: the answer of POST /energy/orders when it confirms one accepted order per item.
func confirmsBatch(count int) confirmFunc {
	return func(data any) map[string]any {
		object, ok := data.(map[string]any)
		if !ok {
			return nil
		}
		list, ok := object["orders"].([]any)
		if !ok || len(list) != count {
			return nil
		}
		if _, ok := whole(object["chargedInSun"], 0); !ok {
			return nil
		}
		orders := make([]any, len(list))
		for i, item := range list {
			order := orderSummary(item)
			if order == nil {
				return nil
			}
			orders[i] = order
		}
		copied := make(map[string]any, len(object))
		for k, v := range object {
			copied[k] = v
		}
		copied["orders"] = orders
		return copied
	}
}

// decodeAnswer reads a JSON object into an answer type. Whole numbers written as 17.0 are read as 17; every
// number is read from its exact text.
func decodeAnswer[T any](object map[string]any) (*T, error) {
	raw, err := json.Marshal(wholeNumbers(object))
	if err != nil {
		return nil, err
	}
	var value T
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, err
	}
	return &value, nil
}

func read[T any](c *Client, ctx context.Context, method, path string, options requestOptions) (*T, error) {
	result, err := c.request(ctx, method, path, options)
	if err != nil {
		return nil, err
	}
	object, ok := result.parsed.(map[string]any)
	var value *T
	if ok {
		value, err = decodeAnswer[T](object)
	}
	if !ok || err != nil {
		return nil, &APIError{
			Message:   fmt.Sprintf("%s %s: the answer is not a JSON object of the documented form.", method, path),
			Status:    result.status,
			RequestID: result.requestID,
		}
	}
	return value, nil
}

// confirmation reads a confirmation that the checks accepted; if it still cannot be read, the outcome is unknown.
func confirmation[T any](c *Client, clientOrderID string, confirmed *result) (*T, error) {
	value, err := decodeAnswer[T](confirmed.parsed.(map[string]any))
	if err != nil {
		answer := lastAnswer{status: confirmed.status, requestID: confirmed.requestID}
		return nil, c.unknownOutcome(clientOrderID, fmt.Sprintf("HTTP %d without a readable confirmation", confirmed.status), answer,
			fmt.Sprintf("HTTP %d, not a confirmation of an accepted order", confirmed.status))
	}
	return value, nil
}

func parseRetryAfter(value string, present bool) *int {
	if !present {
		return nil
	}
	value = strings.TrimSpace(value)
	if value != "" && strings.Trim(value, "0123456789") == "" {
		n, err := strconv.Atoi(value)
		if err != nil {
			return nil
		}
		return &n
	}
	moment, err := http.ParseTime(value)
	if err != nil {
		return nil
	}
	seconds := int(math.Max(0, math.Floor(time.Until(moment).Seconds()+0.999)))
	return &seconds
}

var randomMu sync.Mutex
var random = rand.New(rand.NewSource(time.Now().UnixNano()))

func backoff(attempt int) time.Duration {
	base := math.Min(8, 0.5*math.Pow(2, float64(attempt)))
	randomMu.Lock()
	jitter := random.Float64()
	randomMu.Unlock()
	return time.Duration(base * (0.5 + jitter/2) * float64(time.Second))
}

func sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// ---- Transport ----

func (c *Client) redact(text string) string {
	if c.apiKey() == "" {
		return text
	}
	return strings.ReplaceAll(text, c.apiKey(), "[REDACTED]")
}

// clean is a deep copy with the key removed from every string value; names of fields and numbers stay as they are.
func (c *Client) clean(value any) any {
	switch v := value.(type) {
	case string:
		return c.redact(v)
	case map[string]any:
		copied := make(map[string]any, len(v))
		for k, item := range v {
			copied[k] = c.clean(item)
		}
		return copied
	case []any:
		copied := make([]any, len(v))
		for i, item := range v {
			copied[i] = c.clean(item)
		}
		return copied
	}
	return value
}

func (c *Client) emit(event LogEvent) {
	if c.logger == nil {
		return
	}
	event.Code = c.redact(event.Code)
	event.RequestID = c.redact(event.RequestID)
	event.Message = c.redact(event.Message)
	defer func() { _ = recover() }() // a broken logger must not break a purchase
	c.logger(event)
}

type lastAnswer struct {
	status    int
	code      string
	requestID string
}

func (c *Client) unknownOutcome(clientOrderID, why string, last lastAnswer, lastText string) error {
	return &PurchaseOutcomeUnknownError{
		Message: c.redact(fmt.Sprintf("Purchase with ClientOrderID %q: the outcome is unknown, it may have been charged. "+
			"An attempt may have reached Trengy (%s); the last answer: %s. Repeat the same purchase with the same "+
			"ClientOrderID and the same parameters (it never charges twice), or find it with ListOrders. "+
			"Do not buy again with a new ClientOrderID.", clientOrderID, why, lastText)),
		ClientOrderID: clientOrderID,
		Status:        last.status,
		Code:          last.code,
		RequestID:     last.requestID,
	}
}

type requestOptions struct {
	auth          bool
	query         url.Values
	body          any
	purchase      bool
	clientOrderID string
	confirms      confirmFunc
	timeout       time.Duration
	maxRetries    *int
}

type result struct {
	parsed    any
	status    int
	requestID string
}

// noAnswer: no whole answer. status and header are set when the headers came and the body was cut.
type noAnswer struct {
	reason string
	status int
	header http.Header
}

// exchange is one HTTP exchange, all of it within limit.
func (c *Client) exchange(ctx context.Context, method, target string, header http.Header, data []byte, limit time.Duration) (int, http.Header, []byte, *noAnswer) {
	exchangeCtx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	var body io.Reader
	if data != nil {
		body = bytes.NewReader(data)
	}
	request, err := http.NewRequestWithContext(exchangeCtx, method, target, body)
	if err != nil {
		return 0, nil, nil, &noAnswer{reason: err.Error()}
	}
	request.Header = header.Clone()
	reason := func(err error) string {
		if ctx.Err() != nil {
			return "cancelled: " + ctx.Err().Error()
		}
		if exchangeCtx.Err() != nil {
			return "timed out"
		}
		var urlError *url.Error
		if errors.As(err, &urlError) {
			err = urlError.Err
		}
		return err.Error()
	}
	response, err := c.http.Do(request)
	if err != nil {
		return 0, nil, nil, &noAnswer{reason: reason(err)}
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		if exchangeCtx.Err() != nil {
			return 0, nil, nil, &noAnswer{reason: reason(err)}
		}
		// 401 is a refusal by the status alone: a body cut after it changes nothing. Any other cut body has no code read.
		if allowed, known := purchaseRefusals[response.StatusCode]; known && allowed == nil {
			return response.StatusCode, response.Header, nil, nil
		}
		return 0, nil, nil, &noAnswer{reason: fmt.Sprintf("HTTP %d, the body was cut: %s", response.StatusCode, err), status: response.StatusCode, header: response.Header}
	}
	return response.StatusCode, response.Header, raw, nil
}

func headerValue(header http.Header, name string) (string, bool) {
	values, ok := header[http.CanonicalHeaderKey(name)]
	if !ok || len(values) == 0 {
		return "", false
	}
	return values[0], true
}

func (c *Client) request(ctx context.Context, method, path string, options requestOptions) (*result, error) {
	target := c.baseURL + path
	logPath := ""
	if parsed, err := url.Parse(target); err == nil {
		logPath = parsed.Path
	}
	if len(options.query) > 0 {
		target += "?" + options.query.Encode()
		logPath += "?" + options.query.Encode()
	}
	header := http.Header{}
	header.Set("Accept", "application/json")
	header.Set("User-Agent", "trengy-go/"+Version)
	if options.auth {
		if c.apiKey() == "" {
			hint := " or set TRENGY_API_KEY."
			if c.keyIgnored {
				hint = " (TRENGY_API_KEY is used only with https://trengy.io, not with another base URL)."
			}
			return nil, &Error{Message: fmt.Sprintf("%s %s needs an API key: pass WithAPIKey%s Create one at https://trengy.io/account/api-keys", method, path, hint)}
		}
		header.Set("X-Api-Key", c.apiKey())
	}
	// The body is serialized once: every repeat sends exactly the same bytes.
	var data []byte
	if options.body != nil {
		var buffer bytes.Buffer
		encoder := json.NewEncoder(&buffer)
		encoder.SetEscapeHTML(false)
		if err := encoder.Encode(options.body); err != nil {
			return nil, argumentError("the request cannot be written as JSON: " + err.Error())
		}
		data = bytes.TrimRight(buffer.Bytes(), "\n")
		header.Set("Content-Type", "application/json")
	}
	retries := c.maxRetries
	if options.maxRetries != nil {
		retries = *options.maxRetries
	}
	limit := c.timeout
	if options.timeout > 0 {
		limit = options.timeout
	}
	if err := ctx.Err(); err != nil {
		return nil, err // nothing was sent
	}
	cid := options.clientOrderID
	// Purchases: why an earlier attempt may have reached Trengy; empty while every answer was a refusal.
	mayHaveReached := ""

	for attempt := 0; ; attempt++ {
		status, responseHeader, raw, failure := c.exchange(ctx, method, target, header, data, limit)
		if failure != nil {
			reason := c.redact(failure.reason)
			// The headers that did come are kept: the status and X-Request-Id of a cut answer.
			cutID, _ := headerValue(failure.header, "X-Request-Id")
			last := lastAnswer{status: failure.status, requestID: c.redact(cutID)}
			c.emit(LogEvent{Event: "connection_error", Method: method, Path: logPath, Attempt: attempt, Status: failure.status, Message: reason})
			if options.purchase && mayHaveReached == "" {
				if failure.status != 0 {
					mayHaveReached = reason
				} else {
					mayHaveReached = "connection failed: " + reason
				}
			}
			if attempt < retries && ctx.Err() == nil {
				delay := min(backoff(attempt), c.maxRetryDelay)
				c.emit(LogEvent{Event: "retry", Method: method, Path: logPath, Attempt: attempt, Delay: delay})
				if sleep(ctx, delay) == nil {
					continue
				}
			}
			if options.purchase {
				lastText := reason
				if failure.status == 0 {
					lastText = "no answer (" + reason + ")"
				}
				return nil, c.unknownOutcome(cid, mayHaveReached, last, lastText)
			}
			return nil, &APIConnectionError{Message: fmt.Sprintf("%s %s: connection failed (%s).", method, path, reason), cause: ctx.Err()}
		}

		text := strings.ToValidUTF8(string(raw), "�")
		var parsed any
		isJSON := false
		if text != "" {
			isJSON = decodeJSON([]byte(text), &parsed) == nil
			if !isJSON {
				parsed = nil
			}
		}
		object, _ := parsed.(map[string]any)
		var code *string
		if object != nil {
			if s, ok := object["code"].(string); ok {
				code = &s
			}
		}
		headerID, hasHeaderID := headerValue(responseHeader, "X-Request-Id")
		requestID := headerID
		if !hasHeaderID && object != nil {
			if s, ok := object["requestId"].(string); ok {
				requestID = s
			}
		}
		answer := lastAnswer{status: status, requestID: c.redact(requestID)}
		if code != nil {
			answer.code = c.redact(*code)
		}
		c.emit(LogEvent{Event: "response", Method: method, Path: logPath, Attempt: attempt, Status: status, Code: answer.code, RequestID: answer.requestID})

		if status >= 200 && status < 300 {
			if options.purchase {
				var confirmed map[string]any
				if options.confirms != nil && isJSON {
					confirmed = options.confirms(parsed)
				}
				if confirmed != nil {
					return &result{parsed: confirmed, status: status, requestID: answer.requestID}, nil
				}
				return nil, c.unknownOutcome(cid, fmt.Sprintf("HTTP %d without a readable confirmation", status), answer,
					fmt.Sprintf("HTTP %d, not a confirmation of an accepted order", status))
			}
			if !isJSON {
				return nil, &APIError{Message: fmt.Sprintf("%s %s: the answer is not JSON.", method, path), Status: status, RequestID: answer.requestID}
			}
			return &result{parsed: parsed, status: status, requestID: answer.requestID}, nil
		}

		retryAfterText, hasRetryAfter := headerValue(responseHeader, "Retry-After")
		retryAfter := parseRetryAfter(retryAfterText, hasRetryAfter)
		contentType, _ := headerValue(responseHeader, "Content-Type")
		if options.purchase && !isDocumentedRefusal(status, mediaType(contentType), object, code) && mayHaveReached == "" {
			mayHaveReached = fmt.Sprintf("HTTP %d", status)
			if answer.code != "" {
				mayHaveReached += " " + answer.code
			}
		}
		retryable := status == 429 || status == 503 || (!options.purchase && (status == 502 || status == 504))
		if retryable && attempt < retries && ctx.Err() == nil {
			delay := min(backoff(attempt), c.maxRetryDelay)
			if retryAfter != nil {
				delay = time.Duration(*retryAfter) * time.Second
			}
			if delay <= c.maxRetryDelay {
				c.emit(LogEvent{Event: "retry", Method: method, Path: logPath, Attempt: attempt, Status: status, Code: answer.code, RequestID: answer.requestID, Delay: delay})
				if sleep(ctx, delay) == nil {
					continue
				}
			}
		}

		var message string
		if status >= 300 && status < 400 {
			message = fmt.Sprintf("%s %s: HTTP %d, redirect refused (the API key is never sent to another address).", method, path, status)
		} else {
			describe := ""
			if object != nil {
				if s, ok := object["message"].(string); ok {
					describe = s
				} else if s, ok := object["title"].(string); ok {
					describe = s
				}
			} else if text != "" {
				describe = text
				if runes := []rune(text); len(runes) > 200 {
					describe = string(runes[:200])
				}
			}
			message = fmt.Sprintf("%s %s: HTTP %d", method, path, status)
			if code != nil && *code != "" {
				message += " " + *code
			}
			if describe != "" {
				message += ": " + describe
			}
			if headerID != "" {
				message += fmt.Sprintf(" (X-Request-Id %s)", headerID)
			}
		}
		message = c.redact(message)
		if options.purchase && mayHaveReached != "" {
			return nil, c.unknownOutcome(cid, mayHaveReached, answer, message)
		}
		var details map[string]any
		if object != nil {
			details = c.clean(object).(map[string]any)
		}
		return nil, apiErrorFor(&APIError{Message: message, Status: status, Code: answer.code, RequestID: answer.requestID, RetryAfter: retryAfter, Details: details})
	}
}
