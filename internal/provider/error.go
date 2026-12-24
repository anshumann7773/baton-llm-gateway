package provider

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Kind sorts failures by what should happen next.
type Kind string

const (
	// The provider is in trouble. Another one may do better.
	Overloaded    Kind = "overloaded"
	RateLimited   Kind = "rate_limited"
	ServerError   Kind = "server_error"
	Unreachable   Kind = "unreachable"
	Slow          Kind = "slow"    // no first word in time
	Stalled       Kind = "stalled" // began, then went silent
	CutOff        Kind = "cut_off" // the connection ended before the answer did
	Misconfigured Kind = "misconfigured"

	// The provider can't do what this request needs, but another one might. This
	// says nothing about how the provider is doing.
	Unsuited Kind = "unsuited"

	// The request itself is at fault, and would fail anywhere.
	BadRequest Kind = "bad_request"

	// The gateway stopped it: the client left, or another provider was faster.
	Cancelled Kind = "cancelled"
)

type Error struct {
	Kind       Kind
	Status     int // of the provider's answer, if there was one
	Message    string
	RetryAfter time.Duration
}

func (e *Error) Error() string {
	if e.Status != 0 {
		return fmt.Sprintf("%s (HTTP %d): %s", e.Kind, e.Status, e.Message)
	}
	return fmt.Sprintf("%s: %s", e.Kind, e.Message)
}

// WorthAnotherTry tells whether a different provider could succeed.
func (e *Error) WorthAnotherTry() bool { return e.Kind != BadRequest && e.Kind != Cancelled }

// Unbilled tells whether the provider turned the request away before any model
// saw it.
func (e *Error) Unbilled() bool {
	switch e.Kind {
	case Overloaded, RateLimited, Unreachable, Misconfigured, Unsuited, BadRequest:
		return true
	case ServerError:
		return e.Status != 0
	}
	return false
}

func statusError(resp *http.Response) *Error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	code, message := errorText(body)
	if message == "" {
		message = http.StatusText(resp.StatusCode)
	}
	return &Error{
		Kind:       kindOf(resp.StatusCode, code),
		Status:     resp.StatusCode,
		Message:    message,
		RetryAfter: retryAfter(resp.Header.Get("Retry-After")),
	}
}

func kindOf(status int, code string) Kind {
	switch {
	case code == "insufficient_quota":
		return Misconfigured // the account is out of money: waiting won't help
	case status == 429:
		return RateLimited
	case status == 503 || status == 529:
		return Overloaded
	case status == 401 || status == 402 || status == 403 || status == 404:
		return Misconfigured
	case status == 408 || status == 409 || status >= 500:
		return ServerError
	}
	return BadRequest
}

// streamError reads an error that arrives in the middle of a stream.
func streamError(raw []byte) *Error {
	code, message := errorText(raw)
	kind := ServerError
	switch code {
	case "overloaded_error":
		kind = Overloaded
	case "rate_limit_error", "rate_limit_exceeded":
		kind = RateLimited
	case "invalid_request_error":
		kind = BadRequest
	}
	return &Error{Kind: kind, Message: message}
}

// errorText finds the code and message in {"error": {...}} or {"error": "..."}.
func errorText(body []byte) (code, message string) {
	var outer struct {
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal(body, &outer) != nil {
		return "", strings.TrimSpace(string(body[:min(len(body), 300)]))
	}
	var inner struct {
		Type    string `json:"type"`
		Code    any    `json:"code"`
		Message string `json:"message"`
	}
	if json.Unmarshal(outer.Error, &inner) == nil {
		if code, ok := inner.Code.(string); ok && code != "" {
			return code, inner.Message
		}
		return inner.Type, inner.Message
	}
	json.Unmarshal(outer.Error, &message)
	return "", message
}

func retryAfter(header string) time.Duration {
	if seconds, err := strconv.ParseFloat(header, 64); err == nil && seconds > 0 {
		return time.Duration(seconds * float64(time.Second))
	}
	if at, err := http.ParseTime(header); err == nil {
		return max(0, time.Until(at))
	}
	return 0
}
