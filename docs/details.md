# Trengy for Go: details

Fine points that the [README](https://github.com/trengy-io/trengy-go/blob/main/README.md) leaves out.

## `ClientOrderID`

- Required for `CreateOrder`, `CreateOrders` and `BuyAndWait`.
- Up to 64 characters, counted in UTF-16 code units, as the API counts them. It must be valid UTF-8.
- Unique in your account.
- A `ClientOrderID` that contains the API key is refused before sending, also by `WaitForOrder`.

## Automatic repeats

- The library repeats a purchase by itself only after a connection failure, 429 (it waits for `Retry-After`) and 503.
- Every repeat has the same body and the same `ClientOrderID`, so the API returns the same order instead of charging again.
- `WithMaxRetries` (0 to 10, default 2) and `WithMaxRetryDelay` (default 60 s) limit the repeats.
- Reads are also repeated after 502 and 504.

## When "nothing was charged" is proven

The outcome of a purchase is known only when the API confirmed the order, or when every attempt got a
refusal that the API contract describes for its status, in its documented form:

| Status | Counts as a refusal when |
|---|---|
| 401 | always, by the status alone, even when the body is cut |
| 400 | `application/json` with code `insufficient_balance`, `invalid_address`, `receiver_not_activated`, `invalid_resource_value`, `invalid_rent_duration`, `invalid_client_order_id`, `key_daily_limit` or `invalid_request` |
| 400 | `application/problem+json` (a validation problem) whose `errors` is a non-empty object of string arrays |
| 403 | `application/json` with code `forbidden` or `recipient_not_allowed` |
| 409 | `application/json` with code `idempotency_conflict` or `price_changed` |
| 429 | `application/json` with code `rate_limited` |
| 503 | `application/json` with code `system_inactive` or `check_unavailable` |

If any attempt may have reached the API, the call returns `*PurchaseOutcomeUnknownError`, even when a later
attempt was refused. Such attempts are:

- no answer, or a cut answer (other than 401);
- 500, 502, 504;
- an HTML page;
- a code of another status, such as 409 `rate_limited`;
- a 200 without a readable confirmation.

A refusal speaks only about that call. If an earlier call with the same `ClientOrderID` had an unknown
outcome, that outcome stays unknown. Repeat the purchase with the same `ClientOrderID` and the same
parameters, or find it with `ListOrders`. A new `ClientOrderID` would be a second purchase.

`*PurchaseOutcomeUnknownError` never wraps an `*APIError`: `errors.As(err, &apiErr)` is true only for a
proven refusal. The "no" rows of the README error table follow the same rule.

## `BuyAndWait` and `WaitForOrder`

- They ask for the status every `PollInterval` (default 3 s) until `ResourcesDelegated` (delivered)
  or `Refunded` (not delivered, the money is back on the balance). `Refunded` is a normal result, not an error.
- `Timeout` (default 300 s) and `PollInterval` are checked before the purchase is sent. Zero means the default.
- `Timeout` is one limit for all status requests and pauses, counted from the moment the order was accepted.
- Sending the purchase is not part of `Timeout`. It is bounded by the client timeout and max retries.
- An answer that comes after the limit is not used.
- When the time runs out, or the context ends the waiting, `*WaitTimeoutError` is returned with `OrderID`.
  It does not mean "not bought".
- A status answer that names another order is not taken: it returns `*OrderCheckFailedError`.
- When the purchase answer already has a final status (a repeat of a finished order), `BuyAndWait`
  returns it at once in `result.Accepted`, with `result.Order` nil. `GetOrder(id)` has the delegation hash.

## Contexts

- Every method takes a `context.Context`. A context that is already done returns its error, and nothing is sent.
- A context that ends during a read returns `*APIConnectionError`; `errors.Is(err, context.Canceled)` works on it.
- A context that ends during a purchase stops the repeats. If an attempt may have reached the API, the result is
  `*PurchaseOutcomeUnknownError`.

## Answers and units

- Answers are structs with the documented fields. `Raw` holds the whole JSON object, new fields included.
- Whole numbers written as `17.0` are read as `17`.
- Numbers in `Raw` and in `Details` of errors are `json.Number` with their exact text: integers beyond 2^53
  are read exactly, never rounded through `float64`.
- 1 TRX = 1 000 000 SUN. Prices are in SUN per unit of Energy, balances in TRX.
- An unknown status is not final. `IsFinalStatus(status, trengy.KindAPI)` follows that rule.
- Of the optional query parameters, only `extended` of `GET /energy/info` is offered. Other API options,
  such as the server-side `wait=1`, are not: `WaitForOrder` polls instead.

## Batch and quote items

Items of `CreateOrders` and `Quote` are `trengy.BatchItem` values:

- `{ReceiveAddress: "...", ResourceValue: 65000}`, or
- `{ReceiveAddress: "...", Transfers: 1}`.

Use `Transfers` (1 to 30) for every item, or `ResourceValue` (at least 32000) for every item.
`CreateOrders` takes up to 20 items. A zero field is not sent.

## Methods and API paths

| Method | API |
|---|---|
| `GetEnergyInfo` | `GET /energy/info` |
| `GetDepositOrder` | `GET /energy/order/{depositHash}` |
| `CreateOrder` | `POST /energy/order` |
| `CreateOrders` | `POST /energy/orders` |
| `Quote` | `POST /energy/quote` |
| `GetOrder` | `GET /energy/order/api/{id}` |
| `ListOrders` | `GET /energy/orders` |
| `GetAccountInfo` | `GET /account/info` |
| `GetBalance` | `GET /account/balance` |
| `GetRechargeAddress` | `GET /account/recharge-address` |
| `WaitForOrder` | polls `GET /energy/order/api/{id}` |
| `BuyAndWait` | `CreateOrder` + `WaitForOrder` |

## Errors

- Wrong arguments or options (a missing `ClientOrderID`, a bad address, an amount out of range) return an
  `*ArgumentError` before anything is sent. It matches `ErrInvalidArgument`, not `ErrTrengy`.
- `*APIError` is in every HTTP error. It has `Status`, `Code` (empty when the body has none),
  `RequestID` (the `X-Request-Id` header), `RetryAfter` (seconds) and `Details` (the parsed body).
- `*PurchaseOutcomeUnknownError` has `ClientOrderID`, `Status` (0 when there was no answer), `Code` and `RequestID`.
- `*OrderCheckFailedError` has `OrderID`, `ClientOrderID`, `LastStatus` and `Cause`, the error of the check.
  `Cause` is a field, not `Unwrap`, so this error is never taken for a refusal.
- `*WaitTimeoutError` has `OrderID` and `LastStatus`.
- `*ServiceUnavailableError` covers `system_inactive`, `check_unavailable` and server failures of a read.
- `*PermissionDeniedError` covers `forbidden` (a read-only key) and `recipient_not_allowed`.
- `*NotFoundError` means no such order, or a TRX transfer that the API has not seen yet.
- `*RateLimitError` has the pause the API asks for in `RetryAfter`.
- Branch on the type, `Status` and `Code`, never on the message text. New codes may appear.

## Key handling

- Without `WithAPIKey`, the client takes the `TRENGY_API_KEY` environment variable, but only with the default
  address `https://trengy.io`. With another base URL, pass the key yourself.
- Only `https` base URLs are accepted (plain `http` only for `localhost`).
- The key is sent only in the `X-Api-Key` header, never in a URL. Redirects are not followed, so the key
  never goes to another address. Each request opens its own connection; proxies from the environment are used
  as by `net/http`, except for `localhost`.
- The key is removed from every string value of error messages, error fields and log events, even when an answer
  repeats it. Names of fields and numbers are kept as they are.
- `fmt` never prints the key: not for the client, not for a copy of it.
- A key must be printable ASCII, at least 16 characters.

## Logging

- `WithLogger` gets a `LogEvent` for each answer, repeat and connection failure. A panic in it is ignored.
- The client timeout covers one request, including reading the whole answer.

## Support

https://t.me/trengy_support_bot
