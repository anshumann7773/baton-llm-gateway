// Package chat is the gateway's own form of a conversation. Requests in the
// OpenAI or Anthropic format are turned into it, and each provider turns it
// into what its API expects, so any client can be served by any provider.
package chat

import "encoding/json"

type Role string

const (
	System    Role = "system"
	User      Role = "user"
	Assistant Role = "assistant"
)

type Request struct {
	Route      string // the model name the client asked for
	Messages   []Message
	Tools      []Tool
	ToolChoice ToolChoice
	Schema     *Schema // set when the answer must be JSON
	MaxTokens  int
	Sampling   Sampling
	Stop       []string

	// Fields the gateway doesn't know. They go only to a provider that speaks
	// the same format as the client.
	Extra  map[string]json.RawMessage
	Format Format
}

// Format is the API format a client speaks.
type Format string

const (
	OpenAI    Format = "openai"
	Anthropic Format = "anthropic"
)

type Sampling struct {
	Temperature *float64
	TopP        *float64
}

type Message struct {
	Role  Role
	Parts []Part
}

// Part is one piece of a message. Exactly one of the pointers is set, or none
// for plain text.
type Part struct {
	Text       string
	Image      *Image
	ToolCall   *ToolCall
	ToolResult *ToolResult
	Thinking   *Thinking

	// CacheControl is Anthropic's mark for prompt caching.
	CacheControl json.RawMessage
}

type Image struct {
	URL       string // a link, or empty when Data is set
	MediaType string
	Data      string // base64
	Detail    string // OpenAI's wish for more or fewer pixels
}

type ToolCall struct {
	ID        string
	Name      string
	Arguments string // JSON
}

type ToolResult struct {
	ID      string
	Text    string
	Images  []Image
	IsError bool
}

// Thinking is a block of a model's reasoning. Only the model that wrote it can
// read it, so it is kept as it came.
type Thinking struct {
	Raw json.RawMessage
}

type Tool struct {
	Name        string
	Description string
	Parameters  json.RawMessage // JSON schema
	Strict      bool

	CacheControl json.RawMessage
	Raw          json.RawMessage // a tool the provider runs itself, such as web search
}

type ToolChoice struct {
	Mode       string // "", "auto", "none", "required" or "tool"
	Name       string // for "tool"
	NoParallel bool
}

// Schema asks for JSON. Without a Definition any JSON will do.
type Schema struct {
	Name       string
	Definition json.RawMessage
	Strict     bool
}

// Text returns the text of a message, without its other parts.
func (m Message) Text() string {
	var text string
	for _, part := range m.Parts {
		text += part.Text
	}
	return text
}
