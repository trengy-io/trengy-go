# Changelog

## 0.1.0 - 2026-12-26

- First release: every current method of Trengy API v1 (energy info, order by TRX transfer hash,
  purchase, batch purchase, quote, order status, order list, account info, balance, top-up address).
  The same methods and rules as the Python, JavaScript and PHP clients.
- `BuyAndWait` / `WaitForOrder`: poll until `ResourcesDelegated` or `Refunded`; one time limit for all
  status requests and pauses, counted from acceptance. `*OrderCheckFailedError` when the status check of an
  accepted order fails.
- Safe automatic repeats of purchases (same body, same `ClientOrderID`) after a connection failure, 429 and 503.
- `*PurchaseOutcomeUnknownError` (with `ClientOrderID`, `Status`, `Code`, `RequestID`) whenever a purchase
  may have reached the API and no answer proved the outcome; a 200 without a readable confirmation counts.
- Typed errors with HTTP status, `Code` and `X-Request-Id`; the key is removed from every string value of errors
  and log events (names of fields are kept).
- `TRENGY_API_KEY` is used only with `https://trengy.io`; documented argument bounds are checked before sending.
- Numbers are read exactly: integer fields and the `json.Number` values of `Raw` and `Details` keep integers
  beyond 2^53 as they are.
- Every method takes a `context.Context`. No dependencies, Go 1.22+.
