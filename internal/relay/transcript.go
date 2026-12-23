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
			"Your answer was cut off by a technical fault. Continue it from the exact place where it stops. " +
			"Start by repeating its last words, which are given below, character for character, and go straight on from there. " +
			"Don't mention the interruption, don't apologise and don't start over.\n\n" +
			"<last_words>" + t.anchor() + "</last_words>"}}})
	}
	return &rest
}

// seam joins the second part of an answer to the first. A model that was asked
// to repeat the last words shows with them exactly where it carries on, down to
// the space between two words. The seam holds the text back until it has found
// them, and cuts them off.
type seam struct {
	said   string
	anchor string
	held   string
	open   bool
}

func (t *transcript) seam(continues bool, target Target) *seam {
	if !continues || target.Model.Prefill {
		return &seam{}
	}
	return &seam{said: t.text.String(), anchor: t.anchor(), open: true}
}

func (s *seam) join(text string) string {
	if !s.open {
		return text
	}
	s.held += text
	i, wait := strings.Index(s.held, s.anchor), 3*anchorLength
	if len(s.anchor) < sure {
		// So few letters turn up anywhere. They count only at the start.
		wait = len(s.anchor)
	}
	if i == 0 || i > 0 && len(s.anchor) >= sure {
		s.open = false
		return s.held[i+len(s.anchor):]
	}
	if len(s.held) < wait {
		return ""
	}
	return s.flush()
}

// flush gives out what was held back when the last words didn't turn up as they
// should have.
func (s *seam) flush() string {
	if !s.open {
		return ""
	}
	s.open = false
	text := strings.TrimPrefix(s.held, "<last_words>")
	if strings.HasPrefix(s.anchor, text) {
		return ""
	}
	if n := repeated(s.said, text); n > 0 {
		return text[n:]
	}
	before, _ := utf8.DecodeLastRuneInString(s.said)
	after, _ := utf8.DecodeRuneInString(text)
	if unicode.IsSpace(before) {
		return strings.TrimLeft(text, " ")
	}
	if unicode.IsLetter(before) && unicode.IsLetter(after) || strings.ContainsRune(".,;:!?", before) && !unicode.IsSpace(after) {
		return " " + text
	}
	return text
}

// sure is the length from which on a match is no accident.
const sure = 20

// repeated is the length of the part of text to cut off, because it ends with
// words that said ends with too. Short matches can be chance, so they count
// only at the start of the text, and not if the text begins with a space: then
// the model has just gone on.
func repeated(said, text string) int {
	const least = 8
	for n := min(len(said), len(text)); n >= least; n-- {
		i := strings.Index(text, said[len(said)-n:])
		if n >= sure && i >= 0 || i == 0 && text[0] != ' ' {
			return i + n
		}
	}
	return 0
}
