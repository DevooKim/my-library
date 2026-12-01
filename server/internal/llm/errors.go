package llm

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/openai/openai-go/v3"
)

// Kind classifies a failed call. Only malformed output (InvalidOutput,
// Truncated) is retried, exactly once.
type Kind string

const (
	KindDisabled      Kind = "disabled"       // LLM_ENABLED is false; nothing was sent
	KindNotConfigured Kind = "not_configured" // a required variable is missing; nothing was sent
	KindInvalidOutput Kind = "invalid_output" // not JSON, or fails the schema or the caller's check
	KindTruncated     Kind = "truncated"      // cut off at the token limit (malformed: retried once)
	KindRefused       Kind = "refused"        // model refusal or content filter
	KindCanceled      Kind = "canceled"       // the caller's context was canceled
	KindTimeout       Kind = "timeout"        // a deadline passed (ours or the provider's)
	KindRateLimited   Kind = "rate_limited"   // 429
	KindQuota         Kind = "quota"          // 429 insufficient_quota: billing or credit
	KindAuth          Kind = "auth"           // 401/403: wrong or revoked key
	KindBadRequest    Kind = "bad_request"    // 400/404/422: e.g. unknown model or unsupported schema
	KindProvider      Kind = "provider"       // 5xx or another unexpected status
	KindNetwork       Kind = "network"        // could not reach the base URL
)

// Error carries only the kind and the HTTP status. It never includes the
// provider's response body, the request URL or any header, so it is safe to
// log, store and return.
type Error struct {
	Kind   Kind
	Status int // provider HTTP status, 0 when there was no response
}

func (e *Error) Error() string {
	if e.Status != 0 {
		return "llm: " + string(e.Kind) + " (HTTP " + strconv.Itoa(e.Status) + ")"
	}
	return "llm: " + string(e.Kind)
}

// KindOf returns the kind of err, or "" for nil and KindProvider for unknown errors.
func KindOf(err error) Kind {
	if err == nil {
		return ""
	}
	var e *Error
	if errors.As(err, &e) {
		return e.Kind
	}
	return KindProvider
}

// classify turns an SDK or transport error into a safe *Error. The original
// error is dropped on purpose: *url.Error and similar embed the full URL.
func classify(parent, attempt context.Context, err error) *Error {
	if errors.Is(parent.Err(), context.Canceled) {
		return &Error{Kind: KindCanceled}
	}
	if parent.Err() != nil || errors.Is(attempt.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		return &Error{Kind: KindTimeout}
	}
	var api *openai.Error
	if errors.As(err, &api) {
		e := &Error{Status: api.StatusCode}
		switch {
		case api.StatusCode == http.StatusUnauthorized || api.StatusCode == http.StatusForbidden:
			e.Kind = KindAuth
		case api.StatusCode == http.StatusTooManyRequests && api.Code == "insufficient_quota":
			e.Kind = KindQuota
		case api.StatusCode == http.StatusTooManyRequests:
			e.Kind = KindRateLimited
		case api.StatusCode == http.StatusRequestTimeout || api.StatusCode == http.StatusGatewayTimeout:
			e.Kind = KindTimeout
		case api.StatusCode >= 400 && api.StatusCode < 500:
			e.Kind = KindBadRequest
		default:
			e.Kind = KindProvider
		}
		return e
	}
	if errors.Is(err, context.Canceled) {
		return &Error{Kind: KindCanceled}
	}
	return &Error{Kind: KindNetwork}
}
