package chat

const (
	messageOverhead = 12   // role marks and separators around each message
	toolOverhead    = 1000 // the hidden system prompt that explains tool use
	imageTokens     = 5000 // more than the largest image costs at the providers used here
)

// MaxInput is an upper limit for the tokens of a request's input. Tokenizers
// based on byte pairs never make more tokens than there are bytes, so counting
// bytes is safe without knowing any provider's tokenizer.
func (r *Request) MaxInput() int { return r.count(1) }

// GuessInput is a realistic guess, at about four bytes per token.
func (r *Request) GuessInput() int { return r.count(4) }

func (r *Request) count(bytesPerToken int) int {
	bytes, tokens := 0, messageOverhead
	for _, m := range r.Messages {
		tokens += messageOverhead
		for _, p := range m.Parts {
			bytes += len(p.Text)
			switch {
			case p.Image != nil:
				tokens += imageTokens
			case p.ToolCall != nil:
				bytes += len(p.ToolCall.ID) + len(p.ToolCall.Name) + len(p.ToolCall.Arguments)
			case p.ToolResult != nil:
				bytes += len(p.ToolResult.ID) + len(p.ToolResult.Text)
				tokens += imageTokens * len(p.ToolResult.Images)
			case p.Thinking != nil:
				bytes += len(p.Thinking.Raw)
			}
		}
	}
	for _, t := range r.Tools {
		bytes += len(t.Name) + len(t.Description) + len(t.Parameters) + len(t.Raw)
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

// Caches tells whether the request asks for prompt caching, which makes a part
// of the input dearer.
func (r *Request) Caches() bool {
	if _, ok := r.Extra["cache_control"]; ok {
		return true
	}
	for _, m := range r.Messages {
		for _, p := range m.Parts {
			if p.CacheControl != nil {
				return true
			}
		}
	}
	for _, t := range r.Tools {
		if t.CacheControl != nil {
			return true
		}
	}
	return false
}
