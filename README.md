# Trengy for Go

Go client for [Trengy](https://trengy.io): rent TRON Energy for your USDT TRC-20 transfers.
API guide: https://trengy.io/developers

- Every method of API v1, with typed answers.
- Buy Energy and wait for delivery in one call: `BuyAndWait`.
- Safe repeats: the same order is never charged twice.
- No dependencies. Go 1.22 or newer.

[![Go Reference](https://pkg.go.dev/badge/github.com/trengy-io/trengy-go.svg)](https://pkg.go.dev/github.com/trengy-io/trengy-go)

## Install

```bash
go get github.com/trengy-io/trengy-go
```

## Quick start

Get the current price. No key is needed:

```go
package main

import (
	"context"
	"fmt"
	"log"

	"github.com/trengy-io/trengy-go"
)

func main() {
	client, err := trengy.New()
	if err != nil {
		log.Fatal(err)
	}
	info, err := client.GetEnergyInfo(context.Background(), nil)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(info.IsSystemActive, info.EnergyUnitPriceInSun, info.MinEnergyOrderAmount)
}
```

Example output. The price is in SUN per unit of Energy (1 TRX = 1 000 000 SUN):

```text
true 38 32000
```

## Buy Energy

1. Create an API key at https://trengy.io/account/api-keys.
2. Top up your balance: `GetRechargeAddress` gives the address, `GetBalance` shows the balance.
3. Buy with `BuyAndWait`. It sends the order and waits until the Energy is delivered.

```go
ctx := context.Background()
client, err := trengy.New(trengy.WithAPIKey(os.Getenv("TRENGY_API_KEY")))
if err != nil {
	log.Fatal(err)
}
account, err := client.GetAccountInfo(ctx)
if err != nil {
	log.Fatal(err)
}
request := trengy.CreateOrderRequest{
	ReceiveAddress: "<recipient address>",        // TRON address that gets the Energy
	ResourceValue:  65000,                        // Energy units
	ClientOrderID:  "order-2026-001",             // your own unique order number
	ExpectedPrice:  account.EnergyUnitPriceInSun, // refuse if the price changed
}
// Save the request now, before it is sent.

result, err := client.BuyAndWait(ctx, request, nil)
var timeout *trengy.WaitTimeoutError
var checkFailed *trengy.OrderCheckFailedError
var outcomeUnknown *trengy.PurchaseOutcomeUnknownError
switch {
case err == nil:
	// ResourcesDelegated: delivered. Refunded: not delivered, the money is back on the balance.
	fmt.Println("Final status:", result.Status())
case errors.As(err, &timeout):
	// Accepted and paid. Do not buy again: check it later with GetOrder(timeout.OrderID).
	fmt.Println("Accepted, check later:", timeout.OrderID)
case errors.As(err, &checkFailed):
	fmt.Println("Accepted, check later:", checkFailed.OrderID)
case errors.As(err, &outcomeUnknown):
	// Maybe paid. Send the same request again, with the same ClientOrderID.
	fmt.Println("Outcome unknown, repeat the same request:", outcomeUnknown.ClientOrderID)
default:
	// A refusal or a wrong argument: this call charged nothing.
	log.Fatal(err)
}
```

> **Rule:** save the request before you send it. If the outcome is unknown, send the **same request
> with the same `ClientOrderID`** again: you get the same order, never a second charge.
> A new `ClientOrderID` is a new purchase.

## Safe purchases in production

This example keeps the request and the order state in a file (use your database in production).
Run it again after any crash: it never buys twice.

```go
ctx := context.Background()
client, err := trengy.New(trengy.WithAPIKey(os.Getenv("TRENGY_API_KEY")))
if err != nil {
	log.Fatal(err)
}

// Keep the order outside the process (a file here, your database in production).
type saved struct {
	Request trengy.CreateOrderRequest
	State   string
	OrderID int64
}
const file = "order-2026-001.json"
var state saved
if raw, err := os.ReadFile(file); err == nil {
	if err := json.Unmarshal(raw, &state); err != nil {
		log.Fatal(err)
	}
}
if state.Request.ClientOrderID == "" {
	account, err := client.GetAccountInfo(ctx)
	if err != nil {
		log.Fatal(err)
	}
	state.Request = trengy.CreateOrderRequest{
		ReceiveAddress: "<recipient address>",        // TRON address that gets the Energy
		ResourceValue:  65000,                        // Energy units
		ClientOrderID:  "order-2026-001",             // your own unique order number: required
		ExpectedPrice:  account.EnergyUnitPriceInSun, // refuse if the price changed
	}
}
save := func(s string, id int64) {
	state.State, state.OrderID = s, id
	raw, _ := json.Marshal(state)
	if err := os.WriteFile(file, raw, 0o600); err != nil {
		log.Fatal(err)
	}
}

if state.State != "accepted" {
	previous := state.State
	// Before every send: from here on it may be charged. Any error but *trengy.APIError leaves "unknown":
	// run again later, the same request never charges twice.
	save("unknown", 0)
	accepted, err := client.CreateOrder(ctx, state.Request)
	var refusal *trengy.APIError
	switch {
	case err == nil:
		save("accepted", accepted.ID)
	case errors.As(err, &refusal):
		// A proven refusal of this call. After an earlier unknown outcome it proves nothing.
		if previous != "unknown" {
			save("refused", 0)
		}
		log.Fatal(err)
	default:
		log.Fatal(err)
	}
}

// Accepted: never buy again, check the order by its number (WaitForOrder waits for the final status).
order, err := client.GetOrder(ctx, state.OrderID)
if err != nil {
	log.Fatal(err)
}
if order.ID != state.OrderID {
	log.Fatalf("asked for order %d, the answer is for %d", state.OrderID, order.ID)
}
fmt.Println("Order", order.ID, order.Status)
```

- Write the state `unknown` before every send. Write `accepted` and the order number after it.
- `accepted`: never buy again. Check the order by its number with `GetOrder` or `WaitForOrder`.
- `unknown`: repeat the same saved request, or find the order with `ListOrders`.
- `*trengy.APIError` is a proven refusal of this call only. An earlier unknown outcome stays unknown.

## Methods

Every method takes a `context.Context` first.

| Method | What it does | Key |
|---|---|---|
| `GetEnergyInfo(ctx, *EnergyInfoOptions)` | Price and limits | no |
| `GetDepositOrder(ctx, depositHash)` | Order paid by a TRX transfer | no |
| `CreateOrder(ctx, CreateOrderRequest)` | Buy Energy for one address | can buy |
| `CreateOrders(ctx, CreateOrdersRequest)` | Buy for up to 20 addresses | can buy |
| `BuyAndWait(ctx, CreateOrderRequest, *WaitOptions)` | `CreateOrder`, then wait for the final status | can buy |
| `Quote(ctx, QuoteRequest)` | Price of a purchase | yes |
| `GetOrder(ctx, id)` | Order status | yes |
| `WaitForOrder(ctx, id, *WaitOptions)` | Wait for the final status | yes |
| `ListOrders(ctx, *ListOrdersOptions)` | Order history (`Limit` up to 100) | yes |
| `GetAccountInfo(ctx)` | Balance, price, top-up address | yes |
| `GetBalance(ctx)` | Balance in TRX | yes |
| `GetRechargeAddress(ctx)` | Your top-up address | yes |

Answers are structs with the documented fields. `Raw` holds the whole answer, new fields included; its numbers
are `json.Number` with their exact text, so large integers are never rounded.
Options that are pointers may be `nil`; zero fields mean "not given".

## Client options

`trengy.New(options...)`:

| Option | Default | Meaning |
|---|---|---|
| `WithAPIKey(key)` | `TRENGY_API_KEY` | Your key. The variable is read only with the default base URL. |
| `WithBaseURL(url)` | `https://trengy.io/api/v1` | API address. `https` only (plain `http` only for `localhost`). |
| `WithTimeout(d)` | `20s` | Time for one request, including reading the answer. |
| `WithMaxRetries(n)` | `2` | Automatic repeats (0 to 10). |
| `WithMaxRetryDelay(d)` | `60s` | Longest pause between repeats. |
| `WithLogger(func(LogEvent))` | none | Gets an event for each answer, repeat and connection failure. |

## Errors

Every error from the API or the network matches `errors.Is(err, trengy.ErrTrengy)`. Use `errors.As` for the type:

| Type | When | Charged? |
|---|---|---|
| `*BadRequestError` (400) | `insufficient_balance`, `invalid_address`, ... | no |
| `*AuthenticationError` (401) | no key, a wrong or revoked key | no |
| `*PermissionDeniedError` (403) | read-only key, recipient not allowed | no |
| `*NotFoundError` (404) | no such order | no |
| `*ConflictError` (409) | `price_changed`, `idempotency_conflict` | no |
| `*RateLimitError` (429) | too many requests | no |
| `*ServiceUnavailableError` (5xx) | sales are off, or a server failure | no |
| `*APIConnectionError` | a read got no answer | no |
| `*PurchaseOutcomeUnknownError` | a purchase may have reached the API | maybe |
| `*WaitTimeoutError` | accepted, no final status in time | yes |
| `*OrderCheckFailedError` | accepted, the status check failed | yes |

- "No" holds only for a documented refusal, and only for this call. Otherwise you get `*PurchaseOutcomeUnknownError`.
- The status errors wrap an `*APIError` with `Status`, `Code`, `RequestID` (for support), `RetryAfter` and `Details`.
- Wrong arguments return an `*ArgumentError` (`errors.Is(err, trengy.ErrInvalidArgument)`) before anything is sent.

## Key safety

- Keep the key on your server only.
- The key goes only in the `X-Api-Key` header. Redirects are not followed.
- The key is removed from error messages and logs.
- One key per program: "read only" where it does not buy, a 24-hour limit, allowed recipients.
- Revoke a leaked key at https://trengy.io/account/api-keys.

## Details

Exact refusal rules, time limits, contexts, key cleaning and other fine points:
https://github.com/trengy-io/trengy-go/blob/main/docs/details.md

## Support

Questions and help: https://t.me/trengy_support_bot

## Links

- Trengy: https://trengy.io
- API guide: https://trengy.io/developers
- Source and issues: https://github.com/trengy-io/trengy-go
- OpenAPI: https://trengy.io/api/v1/openapi.json

## License

MIT
