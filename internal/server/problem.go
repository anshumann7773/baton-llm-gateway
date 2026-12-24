package server

import (
	"errors"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/anshumann7773/baton-llm-gateway/internal/limits"
	"github.com/anshumann7773/baton-llm-gateway/internal/provider"
)

// problem is an error as the client gets to see it.
type problem struct {
	status     int
	code       string
	message    string
	retryAfter time.Duration
}

// explain finds the right words for an error. What went wrong inside the
// gateway stays in its log.
func explain(err error) problem {
	var denied *limits.Denied
	if errors.As(err, &denied) {
		if denied.Reason == limits.OverBudget {
			// Not 429: clients answer that by trying again, which is of no use here.
			return problem{status: http.StatusPaymentRequired, code: "budget_exceeded", message: denied.Error()}
		}
		return problem{status: http.StatusTooManyRequests, code: "rate_limit_exceeded", message: denied.Error(), retryAfter: denied.RetryAfter}
	}
	var failed *provider.Error
	if errors.As(err, &failed) {
		switch failed.Kind {
		case provider.BadRequest, provider.Unsuited:
			return problem{status: http.StatusBadRequest, code: "invalid_request_error", message: failed.Message}
		case provider.RateLimited, provider.Overloaded:
			return problem{status: http.StatusServiceUnavailable, code: "overloaded_error",
				message: "all providers are busy", retryAfter: max(failed.RetryAfter, time.Second)}
		case provider.Slow, provider.Stalled:
			return problem{status: http.StatusGatewayTimeout, code: "timeout_error", message: "no provider answered in time"}
		}
	}
	return problem{status: http.StatusBadGateway, code: "api_error", message: "no provider could answer"}
}

func seconds(d time.Duration) string { return strconv.Itoa(int(math.Ceil(d.Seconds()))) }
