// Package telemetry turns what happens into metrics for Prometheus and traces
// for OpenTelemetry.
package telemetry

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	"go.opentelemetry.io/otel/sdk/trace"
	api "go.opentelemetry.io/otel/trace"

	"github.com/anshumann7773/baton-llm-gateway/internal/chat"
	"github.com/anshumann7773/baton-llm-gateway/internal/limits"
	"github.com/anshumann7773/baton-llm-gateway/internal/provider"
	"github.com/anshumann7773/baton-llm-gateway/internal/relay"
)

var (
	seconds = []float64{.01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 30, 60, 120, 300}

	requests = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "baton_requests_total", Help: "Requests by how they ended: answered, refused_budget, refused_requests, refused_tokens, cancelled, bad_request or failed.",
	}, []string{"team", "route", "result"})
	legs = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "baton_legs_total", Help: "Calls to providers by how they ended: ok, or the kind of error.",
	}, []string{"target", "result"})
	handovers = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "baton_handovers_total", Help: "Answers taken over in the middle, by the target that took over.",
	}, []string{"target"})
	races = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "baton_races_total", Help: "Second calls sent because the first was slow, by whether they won.",
	}, []string{"target", "won"})
	firstWord = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Name: "baton_first_word_seconds", Help: "Time until a provider began to answer.", Buckets: seconds,
	}, []string{"target"})
	duration = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Name: "baton_request_seconds", Help: "Time until the client had its whole answer.", Buckets: seconds,
	}, []string{"route"})
	tokens = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "baton_tokens_total", Help: "Tokens by kind: input, cache_read, cache_write or output.",
	}, []string{"team", "target", "kind"})
	dollars = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "baton_cost_dollars_total", Help: "What the providers charge.",
	}, []string{"team", "target"})
	running = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "baton_running_requests", Help: "Requests being answered right now.",
	})
	overruns = promauto.NewCounter(prometheus.CounterOpts{
		Name: "baton_overruns_total", Help: "Requests that cost more than was set aside for them. Should stay at zero.",
	})
)

// results are the ways a request can end.
var results = []string{"answered", "refused_" + string(limits.OverBudget), "refused_" + string(limits.OverRequests),
	"refused_" + string(limits.OverTokens), "cancelled", "bad_request", "failed"}

// Prepare begins all counters at zero. Prometheus sees only how a counter
// grows, so one that appears with the first failure would hide that failure.
func Prepare(teams, routes, targets []string) {
	for _, team := range teams {
		for _, route := range routes {
			for _, result := range results {
				requests.WithLabelValues(team, route, result)
			}
		}
		for _, target := range targets {
			dollars.WithLabelValues(team, target)
			for name := range tokenKinds(chat.Usage{}) {
				tokens.WithLabelValues(team, target, name)
			}
		}
	}
	for _, target := range targets {
		legs.WithLabelValues(target, "ok")
		for _, kind := range provider.Kinds {
			legs.WithLabelValues(target, string(kind))
		}
		handovers.WithLabelValues(target)
		races.WithLabelValues(target, "yes")
		races.WithLabelValues(target, "no")
	}
}

func tokenKinds(u chat.Usage) map[string]int {
	return map[string]int{"input": u.Input, "cache_read": u.CacheRead, "cache_write": u.CacheWrite + u.CacheWriteLong, "output": u.Output}
}

func Metrics() http.Handler { return promhttp.Handler() }

// Overrun counts a request that cost more than was thought possible.
func Overrun() { overruns.Inc() }

var tracer = otel.Tracer("baton")

// Start sends traces to the address in OTEL_EXPORTER_OTLP_ENDPOINT, if there is
// one. The returned function sends what is left.
func Start(ctx context.Context) (func(context.Context) error, error) {
	otel.SetTextMapPropagator(propagation.TraceContext{})
	if cmp.Or(os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT"), os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT")) == "" {
		return func(context.Context) error { return nil }, nil
	}
	exporter, err := otlptracehttp.New(ctx)
	if err != nil {
		return nil, err
	}
	service, err := resource.Merge(resource.Default(), resource.NewSchemaless(attribute.String("service.name", "baton")))
	if err != nil {
		return nil, err
	}
	traces := trace.NewTracerProvider(trace.WithBatcher(exporter), trace.WithResource(service))
	otel.SetTracerProvider(traces)
	return traces.Shutdown, nil
}

// Record follows one request.
type Record struct {
	team, route string
	began       time.Time
	ctx         context.Context
	span        api.Span
}

func Begin(r *http.Request, id, team, key, route string) *Record {
	ctx := otel.GetTextMapPropagator().Extract(r.Context(), propagation.HeaderCarrier(r.Header))
	ctx, span := tracer.Start(ctx, "chat "+route, api.WithSpanKind(api.SpanKindServer), api.WithAttributes(
		attribute.String("gen_ai.operation.name", "chat"),
		attribute.String("gen_ai.request.model", route),
		attribute.String("baton.request", id),
		attribute.String("baton.team", team),
		attribute.String("baton.key", key),
	))
	running.Inc()
	return &Record{team: team, route: route, began: time.Now(), ctx: ctx, span: span}
}

func (r *Record) Refused(err error) {
	result := "failed"
	var denied *limits.Denied
	if errors.As(err, &denied) {
		result = "refused_" + string(denied.Reason)
	}
	r.close(result, err)
}

func (r *Record) close(result string, err error) {
	running.Dec()
	requests.WithLabelValues(r.team, r.route, result).Inc()
	r.span.SetAttributes(attribute.String("baton.result", result))
	if err != nil {
		r.span.SetStatus(codes.Error, err.Error())
	}
	r.span.End()
}

// Moment records a call to a provider when it has ended.
func (r *Record) Moment(m relay.Moment) {
	leg := m.Leg
	switch m.Kind {
	case relay.LegSpoke:
		firstWord.WithLabelValues(leg.Target).Observe(leg.Spoke.Seconds())
	case relay.LegEnded:
		result := kind(leg.Err)
		legs.WithLabelValues(leg.Target, result).Inc()
		dollars.WithLabelValues(r.team, leg.Target).Add(leg.Cost.Dollars())
		for name, n := range tokenKinds(leg.Usage) {
			tokens.WithLabelValues(r.team, leg.Target, name).Add(float64(n))
		}
		r.legSpan(leg, result)
	}
}

func (r *Record) legSpan(leg *relay.Leg, result string) {
	name, model, _ := strings.Cut(leg.Target, "/")
	_, span := tracer.Start(r.ctx, "leg "+leg.Target, api.WithSpanKind(api.SpanKindClient), api.WithTimestamp(leg.Began),
		api.WithAttributes(
			attribute.String("gen_ai.provider.name", name),
			attribute.String("gen_ai.request.model", model),
			attribute.Int("gen_ai.usage.input_tokens", leg.Usage.AllInput()),
			attribute.Int("gen_ai.usage.output_tokens", leg.Usage.Output),
			attribute.String("baton.result", result),
			attribute.Bool("baton.continues", leg.Continues),
			attribute.Bool("baton.hedge", leg.Hedge),
			attribute.Float64("baton.cost_dollars", leg.Cost.Dollars()),
			attribute.Bool("baton.cost_guessed", leg.Guessed),
		))
	if leg.Spoke > 0 {
		span.AddEvent("first word", api.WithTimestamp(leg.Began.Add(leg.Spoke)))
	}
	if leg.Err != nil {
		span.SetStatus(codes.Error, leg.Err.Error())
	}
	span.End(api.WithTimestamp(leg.Began.Add(leg.Took)))
}

func (r *Record) End(o relay.Outcome) {
	for _, leg := range o.Legs {
		if leg.Continues && leg.Answers {
			handovers.WithLabelValues(leg.Target).Inc()
		}
		if leg.Hedge {
			won := "no"
			if leg.Answers {
				won = "yes"
			}
			races.WithLabelValues(leg.Target, won).Inc()
		}
	}
	result := "answered"
	switch kind(o.Err) {
	case "ok":
		duration.WithLabelValues(r.route).Observe(time.Since(r.began).Seconds())
	case string(provider.Cancelled):
		result = "cancelled"
	case string(provider.BadRequest):
		result = "bad_request" // the client's mistake, not a failure
	default:
		result = "failed"
	}
	r.close(result, o.Err)
}

func kind(err error) string {
	var failed *provider.Error
	switch {
	case err == nil:
		return "ok"
	case errors.As(err, &failed):
		return string(failed.Kind)
	case errors.Is(err, context.Canceled):
		return string(provider.Cancelled)
	}
	return "error"
}
