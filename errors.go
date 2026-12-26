package trengy

import "errors"

// ErrTrengy matches, with errors.Is, every error this library returns about the API and the network.
// Wrong arguments match ErrInvalidArgument instead.
var ErrTrengy = errors.New("trengy")

// ErrInvalidArgument matches, with errors.Is, an error about a wrong argument or option.
// Nothing was sent: such an error is returned before any request.
var ErrInvalidArgument = errors.New("trengy: invalid argument")

// ErrorCodes are the refusal codes documented in API v1. New codes may appear: never treat this list as complete.
var ErrorCodes = []string{
	"insufficient_balance",
	"invalid_address",
	"receiver_not_activated",
	"invalid_resource_value",
	"invalid_rent_duration",
	"invalid_client_order_id",
	"invalid_request",
	"system_inactive",
	"address_change_too_soon",
	"forbidden",
	"recipient_not_allowed",
	"key_daily_limit",
	"idempotency_conflict",
	"price_changed",
	"rate_limited",
	"check_unavailable",
}

// ArgumentError is a wrong argument or option. Nothing was sent. It matches ErrInvalidArgument, not ErrTrengy.
type ArgumentError struct {
	Message string
}

func (e *ArgumentError) Error() string        { return e.Message }
func (e *ArgumentError) Is(target error) bool { return target == ErrInvalidArgument }

func argumentError(message string) error { return &ArgumentError{Message: message} }

// Error is an error of this library that has no more specific type, such as a keyed method called without a key.
type Error struct {
	Message string
}

func (e *Error) Error() string        { return e.Message }
func (e *Error) Is(target error) bool { return target == ErrTrengy }

// APIError: the API answered with an error status (or a read method got an answer that is not JSON
// of the documented form).
//
// For CreateOrder and CreateOrders it means that every attempt of this call was refused, so this call
// charged nothing; an answer that does not prove it is a *PurchaseOutcomeUnknownError instead.
// Branch on Status and Code; the message is for people and may change.
//
// The more specific types (*BadRequestError and the others) wrap an *APIError: errors.As with an
// *APIError target finds it in any of them.
type APIError struct {
	Message string
	// Status is the HTTP status.
	Status int
	// Code is the refusal code such as "insufficient_balance"; empty when the body has none.
	Code string
	// RequestID is the X-Request-Id header: give it to support. Empty when the answer had none.
	RequestID string
	// RetryAfter is the number of seconds from Retry-After; nil when the answer had none.
	RetryAfter *int
	// Details is the parsed JSON body of the refusal, when it was a JSON object.
	Details map[string]any
}

func (e *APIError) Error() string        { return e.Message }
func (e *APIError) Is(target error) bool { return target == ErrTrengy }

// BadRequestError is 400: refused, nothing charged.
type BadRequestError struct{ *APIError }

// AuthenticationError is 401: no key, a wrong or revoked key.
type AuthenticationError struct{ *APIError }

// PermissionDeniedError is 403: "forbidden" (read-only key) or "recipient_not_allowed".
type PermissionDeniedError struct{ *APIError }

// NotFoundError is 404: no such order (or a TRX transfer that is not seen yet).
type NotFoundError struct{ *APIError }

// ConflictError is 409: "idempotency_conflict" or "price_changed", nothing charged.
type ConflictError struct{ *APIError }

// RateLimitError is 429: "rate_limited"; see RetryAfter.
type RateLimitError struct{ *APIError }

// ServiceUnavailableError is 5xx: "system_inactive", "check_unavailable" or a server problem.
type ServiceUnavailableError struct{ *APIError }

func (e *BadRequestError) Unwrap() error         { return e.APIError }
func (e *AuthenticationError) Unwrap() error     { return e.APIError }
func (e *PermissionDeniedError) Unwrap() error   { return e.APIError }
func (e *NotFoundError) Unwrap() error           { return e.APIError }
func (e *ConflictError) Unwrap() error           { return e.APIError }
func (e *RateLimitError) Unwrap() error          { return e.APIError }
func (e *ServiceUnavailableError) Unwrap() error { return e.APIError }

func apiErrorFor(e *APIError) error {
	switch {
	case e.Status >= 300 && e.Status < 400:
		return e
	case e.Status == 400:
		return &BadRequestError{e}
	case e.Status == 401:
		return &AuthenticationError{e}
	case e.Status == 403:
		return &PermissionDeniedError{e}
	case e.Status == 404:
		return &NotFoundError{e}
	case e.Status == 409:
		return &ConflictError{e}
	case e.Status == 429:
		return &RateLimitError{e}
	case e.Status >= 500:
		return &ServiceUnavailableError{e}
	}
	return e
}

// APIConnectionError: a read method got no answer, the connection failed or timed out on every attempt.
// Purchases never return it: see *PurchaseOutcomeUnknownError.
type APIConnectionError struct {
	Message string
	cause   error
}

func (e *APIConnectionError) Error() string        { return e.Message }
func (e *APIConnectionError) Is(target error) bool { return target == ErrTrengy }

// Unwrap gives the context error when the context was cancelled, otherwise nil.
func (e *APIConnectionError) Unwrap() error { return e.cause }

// PurchaseOutcomeUnknownError: a purchase may or may not have been charged.
//
// At least one attempt may have reached Trengy (a lost connection, a timeout, 500/502/504, a 503 without
// a documented code, an unreadable confirmation), and no later answer proved the outcome. A refusal after
// such an attempt does not prove "nothing charged" either. Repeat the same purchase with the same
// ClientOrderID and the same parameters (it never charges twice), or find the order with ListOrders.
// Never buy again with a new ClientOrderID.
type PurchaseOutcomeUnknownError struct {
	Message string
	// ClientOrderID of the purchase: repeat with it.
	ClientOrderID string
	// Status is the HTTP status of the last answer; 0 when the last attempt got no answer.
	Status int
	// Code is the refusal code of the last answer, or empty.
	Code string
	// RequestID is X-Request-Id of the last answer, or empty.
	RequestID string
}

func (e *PurchaseOutcomeUnknownError) Error() string        { return e.Message }
func (e *PurchaseOutcomeUnknownError) Is(target error) bool { return target == ErrTrengy }

// WaitTimeoutError: the order was accepted but did not reach a final status in time (or the context ended
// the waiting). This is NOT "not bought": the order exists and may still be delivered.
type WaitTimeoutError struct {
	Message       string
	OrderID       int64
	ClientOrderID string
	// LastStatus is the last status seen, or empty.
	LastStatus string
}

func (e *WaitTimeoutError) Error() string        { return e.Message }
func (e *WaitTimeoutError) Is(target error) bool { return target == ErrTrengy }

// OrderCheckFailedError: the order was accepted, then checking its status failed with an error that waiting
// does not fix (for example 401 after the key was revoked). This is NOT "not bought": the order exists.
//
// Cause is the error of the status check. It is a field, not Unwrap: errors.As with an *APIError target
// does not find it, so this error is never taken for a refusal.
type OrderCheckFailedError struct {
	Message       string
	OrderID       int64
	ClientOrderID string
	// LastStatus is the last status seen, or empty.
	LastStatus string
	// Cause is the error of the status check, or nil.
	Cause error
}

func (e *OrderCheckFailedError) Error() string        { return e.Message }
func (e *OrderCheckFailedError) Is(target error) bool { return target == ErrTrengy }
