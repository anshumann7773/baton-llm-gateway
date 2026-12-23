// Package provider talks to the APIs that run the models. Every answer is
// streamed, even if the client wants it in one piece: only a stream shows early
// that a provider has stalled, and leaves something to continue from.
package provider

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"net"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/anshumann7773/baton-llm-gateway/internal/chat"
)

// Provider streams answers from one API. The sequence ends after a Finish
// event, or with an *Error.
type Provider interface {
	Stream(ctx context.Context, model Model, req *chat.Request) iter.Seq2[chat.Event, error]
}

// Model is a provider's name for a model, and what has to be known about it.
type Model struct {
	Name string

	// Prefill is true if the model carries on from an answer that was begun for it.
	Prefill bool

	// Drop lists fields the model would reject, such as "temperature".
	Drop []string
}

func (m Model) drops(field string) bool { return slices.Contains(m.Drop, field) }

// New returns the provider that speaks the API of the given kind.
func New(kind, url, key string) (Provider, error) {
	api := api{url: strings.TrimRight(url, "/"), key: key, client: &http.Client{Transport: transport}}
	switch kind {
	case "openai":
		return openAI{api}, nil
	case "anthropic":
		return anthropic{api}, nil
	case "ollama":
		return ollama{api}, nil
	}
	return nil, fmt.Errorf("unknown kind of provider %q (known: openai, anthropic, ollama)", kind)
}

// Go keeps only two idle connections per host by default. A gateway sends
// nearly everything to a few hosts and would open connections all the time.
var transport = &http.Transport{
	Proxy:                 http.ProxyFromEnvironment,
	DialContext:           (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
	TLSHandshakeTimeout:   5 * time.Second,
	MaxIdleConns:          2048,
	MaxIdleConnsPerHost:   1024,
	IdleConnTimeout:       90 * time.Second,
	ForceAttemptHTTP2:     true,
	ExpectContinueTimeout: time.Second,
}

type api struct {
	url    string
	key    string
	client *http.Client
}

// post sends a request and returns the body of the answer, or an *Error.
func (a api) post(ctx context.Context, path string, header http.Header, body any) (io.ReadCloser, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, &Error{Kind: BadRequest, Message: err.Error()}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.url+path, bytes.NewReader(payload))
	if err != nil {
		return nil, &Error{Kind: Misconfigured, Message: err.Error()}
	}
	req.Header = header
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.client.Do(req)
	if err != nil {
		return nil, broken(ctx, Unreachable, err)
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		return nil, statusError(resp)
	}
	return resp.Body, nil
}

// serverSentEvents yields the data of each event. It ends without an error when
// the connection is closed, which is not always the end of the answer.
func serverSentEvents(ctx context.Context, body io.Reader) iter.Seq2[[]byte, error] {
	return func(yield func([]byte, error) bool) {
		for line, err := range lines(ctx, body) {
			if err != nil {
				yield(nil, err)
				return
			}
			if data, ok := bytes.CutPrefix(line, []byte("data:")); ok && !yield(bytes.TrimSpace(data), nil) {
				return
			}
		}
	}
}

func lines(ctx context.Context, body io.Reader) iter.Seq2[[]byte, error] {
	return func(yield func([]byte, error) bool) {
		scanner := bufio.NewScanner(body)
		scanner.Buffer(make([]byte, 0, 16<<10), 16<<20)
		for scanner.Scan() {
			if line := bytes.TrimSpace(scanner.Bytes()); len(line) > 0 && !yield(line, nil) {
				return
			}
		}
		if err := scanner.Err(); err != nil {
			yield(nil, broken(ctx, CutOff, err))
		}
	}
}

// broken describes a connection that failed. If the gateway itself gave up on
// it, the reason is kept in the context.
func broken(ctx context.Context, kind Kind, err error) *Error {
	var reason *Error
	if errors.As(context.Cause(ctx), &reason) {
		return reason
	}
	if ctx.Err() != nil {
		return &Error{Kind: Cancelled, Message: context.Cause(ctx).Error()}
	}
	return &Error{Kind: kind, Message: err.Error()}
}

// sameFormat copies the client's unknown fields if the provider speaks the
// client's format.
func sameFormat(req *chat.Request, format chat.Format, model Model) map[string]any {
	body := map[string]any{}
	if req.Format == format {
		for name, value := range req.Extra {
			if !model.drops(name) {
				body[name] = value
			}
		}
	}
	return body
}

func addSampling(body map[string]any, req *chat.Request, model Model) {
	if t := req.Sampling.Temperature; t != nil && !model.drops("temperature") {
		body["temperature"] = *t
	}
	if p := req.Sampling.TopP; p != nil && !model.drops("top_p") {
		body["top_p"] = *p
	}
}
