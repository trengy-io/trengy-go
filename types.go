package trengy

import "encoding/json"

// Types of the Trengy API v1 (https://trengy.io/api/v1/openapi.json).
//
// The API only adds fields in v1. Every answer type keeps the whole JSON object in Raw, so a field that is
// not listed here can still be read; a new field is never an error.

// EnergyInfo is the answer of GET /energy/info.
type EnergyInfo struct {
	IsSystemActive         bool    `json:"isSystemActive"`
	MaximumEnergyAvailable int64   `json:"maximumEnergyAvailable"`
	EnergyUnitPriceInSun   int64   `json:"energyUnitPriceInSun"`
	MinEnergyOrderAmount   int64   `json:"minEnergyOrderAmount"`
	DepositAddress         *string `json:"depositAddress"`
	ServerTime             string  `json:"serverTime"`
	// Raw is the whole answer, new fields included.
	Raw map[string]any `json:"-"`
}

// DepositOrder is the answer of GET /energy/order/{depositHash}.
type DepositOrder struct {
	DepositHash    string         `json:"depositHash"`
	DelegationHash *string        `json:"delegationHash"`
	RefundHash     *string        `json:"refundHash"`
	Status         string         `json:"status"`
	Created        string         `json:"created"`
	Executed       string         `json:"executed"`
	TargetAddress  *string        `json:"targetAddress"`
	DepositAmount  float64        `json:"depositAmount"`
	EnergyAmount   int64          `json:"energyAmount"`
	Raw            map[string]any `json:"-"`
}

// CreateOrderResponse is the answer of POST /energy/order.
type CreateOrderResponse struct {
	ID           int64          `json:"id"`
	Status       string         `json:"status"`
	ChargedInSun int64          `json:"chargedInSun"`
	PriceInSun   int64          `json:"priceInSun"`
	Balance      float64        `json:"balance"`
	Raw          map[string]any `json:"-"`
}

// APIOrder is the answer of GET /energy/order/api/{id}; also an item of batch answers and of the order list.
type APIOrder struct {
	ID                  int64          `json:"id"`
	ClientOrderID       *string        `json:"clientOrderId"`
	Status              string         `json:"status"`
	ReceiveAddress      string         `json:"receiveAddress"`
	ResourceValue       int64          `json:"resourceValue"`
	RentDurationInHours int64          `json:"rentDurationInHours"`
	ChargedInSun        int64          `json:"chargedInSun"`
	DelegationHash      *string        `json:"delegationHash"`
	Created             string         `json:"created"`
	Updated             string         `json:"updated"`
	Raw                 map[string]any `json:"-"`
}

// RechargeAddress is the answer of GET /account/recharge-address.
type RechargeAddress struct {
	Address             *string        `json:"address"`
	Ready               bool           `json:"ready"`
	NextChangeAllowedAt string         `json:"nextChangeAllowedAt"`
	Raw                 map[string]any `json:"-"`
}

// AccountInfo is the answer of GET /account/info.
type AccountInfo struct {
	Balance              float64         `json:"balance"`
	EnergyUnitPriceInSun int64           `json:"energyUnitPriceInSun"`
	RechargeAddress      RechargeAddress `json:"rechargeAddress"`
	Raw                  map[string]any  `json:"-"`
}

// AccountBalance is the answer of GET /account/balance.
type AccountBalance struct {
	Balance float64        `json:"balance"`
	Raw     map[string]any `json:"-"`
}

// BatchItem is one recipient of a batch or a quote: give ResourceValue or Transfers (zero means not given).
type BatchItem struct {
	ReceiveAddress string `json:"receiveAddress"`
	ResourceValue  int64  `json:"resourceValue,omitempty"`
	Transfers      int64  `json:"transfers,omitempty"`
}

// OrdersResponse is the answer of POST /energy/orders.
type OrdersResponse struct {
	Orders       []APIOrder     `json:"orders"`
	ChargedInSun int64          `json:"chargedInSun"`
	PriceInSun   int64          `json:"priceInSun"`
	Balance      float64        `json:"balance"`
	BalanceSun   string         `json:"balanceSun"`
	Replayed     bool           `json:"replayed"`
	Raw          map[string]any `json:"-"`
}

// OrdersPage is the answer of GET /energy/orders.
type OrdersPage struct {
	Orders  []APIOrder     `json:"orders"`
	Page    int64          `json:"page"`
	Limit   int64          `json:"limit"`
	HasMore bool           `json:"hasMore"`
	Raw     map[string]any `json:"-"`
}

// QuoteItem is one item of a quote answer.
type QuoteItem struct {
	ReceiveAddress string         `json:"receiveAddress"`
	ResourceValue  int64          `json:"resourceValue"`
	Transfers      *int64         `json:"transfers"`
	ChargedInSun   int64          `json:"chargedInSun"`
	Raw            map[string]any `json:"-"`
}

// QuoteResponse is the answer of POST /energy/quote.
type QuoteResponse struct {
	Items        []QuoteItem    `json:"items"`
	ChargedInSun int64          `json:"chargedInSun"`
	PriceInSun   int64          `json:"priceInSun"`
	Raw          map[string]any `json:"-"`
}

// BusinessError is the body of a refusal.
type BusinessError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// BuyAndWaitResult is what BuyAndWait returns: the order in ResourcesDelegated or Refunded. When the
// purchase answer already had a final status (a repeat of a finished order), Order is nil and Accepted is
// that answer, without a delegation hash; GetOrder has it.
type BuyAndWaitResult struct {
	// Order is the order with its final status; nil when Accepted already had one.
	Order *APIOrder
	// Accepted is the answer of the purchase.
	Accepted *CreateOrderResponse
}

// Status is the final status: of Order, or of Accepted when Order is nil.
func (r *BuyAndWaitResult) Status() string {
	if r.Order != nil {
		return r.Order.Status
	}
	return r.Accepted.Status
}

// withRaw decodes b into v (a plain copy of the type) and the whole object into raw, where numbers are
// json.Number with their exact text: integers beyond 2^53 are not rounded.
func withRaw(b []byte, v any, raw *map[string]any) error {
	if err := json.Unmarshal(b, v); err != nil {
		return err
	}
	return decodeJSON(b, raw)
}

func (t *EnergyInfo) UnmarshalJSON(b []byte) error {
	type plain EnergyInfo
	return withRaw(b, (*plain)(t), &t.Raw)
}

func (t *DepositOrder) UnmarshalJSON(b []byte) error {
	type plain DepositOrder
	return withRaw(b, (*plain)(t), &t.Raw)
}

func (t *CreateOrderResponse) UnmarshalJSON(b []byte) error {
	type plain CreateOrderResponse
	return withRaw(b, (*plain)(t), &t.Raw)
}

func (t *APIOrder) UnmarshalJSON(b []byte) error {
	type plain APIOrder
	return withRaw(b, (*plain)(t), &t.Raw)
}

func (t *RechargeAddress) UnmarshalJSON(b []byte) error {
	type plain RechargeAddress
	return withRaw(b, (*plain)(t), &t.Raw)
}

func (t *AccountInfo) UnmarshalJSON(b []byte) error {
	type plain AccountInfo
	return withRaw(b, (*plain)(t), &t.Raw)
}

func (t *AccountBalance) UnmarshalJSON(b []byte) error {
	type plain AccountBalance
	return withRaw(b, (*plain)(t), &t.Raw)
}

func (t *OrdersResponse) UnmarshalJSON(b []byte) error {
	type plain OrdersResponse
	return withRaw(b, (*plain)(t), &t.Raw)
}

func (t *OrdersPage) UnmarshalJSON(b []byte) error {
	type plain OrdersPage
	return withRaw(b, (*plain)(t), &t.Raw)
}

func (t *QuoteItem) UnmarshalJSON(b []byte) error {
	type plain QuoteItem
	return withRaw(b, (*plain)(t), &t.Raw)
}

func (t *QuoteResponse) UnmarshalJSON(b []byte) error {
	type plain QuoteResponse
	return withRaw(b, (*plain)(t), &t.Raw)
}
