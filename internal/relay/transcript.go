package relay

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/anshumann7773/baton-llm-gateway/internal/chat"
)

// transcript is what the client has been told so far.
type transcript struct {
	text      strings.Builder
	pieces    int
	toolCalls int
}

func (t *transcript) add(event chat.Event) {
	t.text.WriteString(event.Text)
	if event.Text != "" {
		t.pieces++
	}
	if event.ToolCall != nil {
		t.toolCalls++
	}
}

func (t *transcript) empty() bool { return t.text.Len() == 0 }

// unfinished tells whether the text clearly stops in the middle. Short answers
// are never counted as such: they may well be a single word.
func (t *transcript) unfinished() bool {
	text := strings.TrimSpace(t.text.String())
	last, _ := utf8.DecodeLastRuneInString(text)
	return len(text) > anchorLength && (unicode.IsLetter(last) || unicode.IsMark(last) || strings.ContainsRune(`,:;-+=([{\`, last))
}

// room is how many tokens the answer may still have.
func (t *transcript) room(req *chat.Request) int {
	if t.empty() {
		return req.MaxTokens
	}
	return req.MaxTokens - chat.GuessOutput(t.pieces, t.text.Len())
}

// canContinue tells whether a target can take over from here. JSON leaves no
// room for a seam that is almost right, so there only a model will do that
// carries on from the exact character.
func (t *transcript) canContinue(req *chat.Request, target Target) bool {
	return t.empty() || req.Schema == nil || target.Model.Prefill
}

// anchorLength is how much of the text a model is asked to repeat, in bytes.
const anchorLength = 60

// anchor is the end of the text so far, beginning with a whole word.
func (t *transcript) anchor() string {
	text := t.text.String()
	if len(text) <= anchorLength {
		return strings.TrimLeftFunc(text, unicode.IsSpace)
	}
	tail := text[len(text)-anchorLength:]
	if i := strings.IndexFunc(tail, unicode.IsSpace); i >= 0 && i < anchorLength/2 {
		return strings.TrimLeftFunc(tail[i:], unicode.IsSpace)
	}
	for !utf8.RuneStart(tail[0]) { // languages that don't put spaces between words
		tail = tail[1:]
	}
	return tail
}

// rest is the request for what is missing of the answer.
func (t *transcript) rest(req *chat.Request, target Target) *chat.Request {
	if t.empty() {
		return req
	}
	rest := *req
	rest.MaxTokens = t.room(req)
	rest.Messages = slices.Clone(req.Messages)
	begun := chat.Part{Text: t.text.String()}
	if last := len(rest.Messages) - 1; rest.Messages[last].Role == chat.Assistant {
		// The client had begun the answer itself.
		rest.Messages[last].Parts = append(slices.Clone(rest.Messages[last].Parts), begun)
	} else {
		rest.Messages = append(rest.Messages, chat.Message{Role: chat.Assistant, Parts: []chat.Part{begun}})
	}
	if !target.Model.Prefill {
		rest.MaxTokens += anchorLength
		rest.Messages = append(rest.Messages, chat.Message{Role: chat.User, Parts: []chat.Part{{Text: "" +
			"The last words of your answer were:\n\n" + t.anchor() + "\n\n" +
			"Then it was cut off by a technical fault. Write these last words again, exactly as they are above, " +
			"and go straight on with the rest of your answer. " +
			"Write nothing else: no comment, no apology, and nothing from before these words."}}})
	}
	return &rest
}
