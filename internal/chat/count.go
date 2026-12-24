package chat

import (
	"encoding/json"
	"strings"
)

const (
	messageOverhead = 12   // role marks and separators around each message
	toolOverhead    = 1000 // the hidden system prompt that explains tool use
	usualImage      = 1500 // tokens
)

// MaxInput is an upper limit for the tokens of a request's input. Tokenizers
// based on byte pairs never make more tokens than there are bytes, so counting
// bytes is safe without knowing any provider's tokenizer. Only for images the
// most they can cost has to be known.
func (r *Request) MaxInput(perImage int) int { return r.count(1, perImage) }

// GuessInput is a realistic guess, at about four bytes per token.
func (r *Request) GuessInput() int { return r.count(4, usualImage) }

func (r *Request) count(bytesPerToken, perImage int) int {
	bytes, tokens := 0, messageOverhead
	for _, m := range r.Messages {
		tokens += messageOverhead
		for _, p := range m.Parts {
			bytes += len(p.Text)
			switch {
			case p.Image != nil:
				tokens += perImage
			case p.ToolCall != nil:
				bytes += len(p.ToolCall.ID) + len(p.ToolCall.Name) + len(p.ToolCall.Arguments)
			case p.ToolResult != nil:
				bytes += len(p.ToolResult.ID) + len(p.ToolResult.Text)
				tokens += perImage * len(p.ToolResult.Images)
			case p.Thinking != nil:
				bytes += len(p.Thinking.Raw)
			}
		}
	}
	for _, t := range r.Tools {
		bytes += len(t.Name) + len(t.Description) + len(t.Parameters) + len(t.Raw)
	}
	for _, value := range r.Extra {
		bytes += len(value)
	}
	if len(r.Tools) > 0 {
		tokens += toolOverhead
	}
	if r.Schema != nil {
		bytes += len(r.Schema.Definition)
		tokens += toolOverhead
	}
	return tokens + (bytes+bytesPerToken-1)/bytesPerToken
}

// GuessOutput guesses the tokens of an answer that arrived without a count,
// because its provider died before sending one. Providers send about one token
// per piece, or several at once.
func GuessOutput(pieces, bytes int) int { return max(pieces, (bytes+3)/4) }

// LongCache tells whether the request may write to a cache that lasts for
// hours, which is dearer than one that lasts for minutes.
func (r *Request) LongCache() bool {
	marks := []json.RawMessage{r.Extra["cache_control"], r.Extra["prompt_cache_options"]}
	for _, m := range r.Messages {
		for _, p := range m.Parts {
			marks = append(marks, p.CacheControl)
		}
	}
	for _, t := range r.Tools {
		marks = append(marks, t.CacheControl)
	}
	for _, raw := range marks {
		var mark struct {
			TTL string `json:"ttl"`
		}
		json.Unmarshal(raw, &mark)
		if strings.HasSuffix(mark.TTL, "h") {
			return true
		}
	}
	return false
}
