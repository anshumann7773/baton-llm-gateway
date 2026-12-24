package relay

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// seam joins the second part of an answer to the first. A model that was asked
// to repeat the last words shows with them exactly where it carries on, down to
// the space between two words. The seam holds the text back until it has found
// them, and cuts them off.
type seam struct {
	said   string
	anchor string
	held   string
	stage  stage
}

type stage int

const (
	open    stage = iota // text goes straight through
	looking              // for the last words
	found                // but not yet what comes after them
)

// sure is the number of letters from which on a match is no accident.
const sure = 20

func (t *transcript) seam(continues bool, target Target) *seam {
	if !continues || target.Model.Prefill {
		return &seam{}
	}
	return &seam{said: t.text.String(), anchor: t.anchor(), stage: looking}
}

// join takes the next piece of text and returns what can be passed on.
func (s *seam) join(text string) string {
	if s.stage == open {
		return text
	}
	s.held += text
	if s.stage == looking && !s.look() {
		return ""
	}
	if s.stage == found && strings.TrimSpace(s.held) == "" {
		return "" // how many spaces there will be decides which of them are new
	}
	return s.flush()
}

// look searches for the last words, and returns false if more text is needed.
func (s *seam) look() bool {
	letters, _ := plain(s.anchor)
	if end := after(s.held, letters); end > 0 {
		s.held, s.stage = s.held[end:], found
		return true
	}
	if len(letters) < sure { // so few turn up anywhere, so they count only at the start
		held, _ := plain(s.held)
		return len(held) >= len(letters)
	}
	return len(s.held) >= 3*anchorLength
}

// flush gives out what is held back.
func (s *seam) flush() string {
	stage, text := s.stage, s.held
	s.stage, s.held = open, ""
	switch stage {
	case open:
		return ""
	case looking:
		// The last words didn't turn up as they should have.
		if strings.HasPrefix(s.anchor, text) {
			return ""
		}
		end := repeated(s.said, text)
		if end == 0 {
			end = strayed(s.anchor, text)
		}
		if end == 0 {
			return space(s.said, text)
		}
		text = text[end:]
	}
	return spaceOnce(s.said, text)
}

// repeated is the length of the part of text to cut off, because it ends with
// words that said ends with too. If there are only a few letters, they have to
// be whole words of said: "The wo" goes on with "world", but "The" has nothing in
// common with "hero".
func repeated(said, text string) int {
	letters, ends := plain(said)
	for n := min(len(letters), len(text)); n >= 2; n-- {
		start := len(letters) - n
		if n < sure && start > 0 && ends[start]-ends[start-1] == 1 {
			continue // the middle of a word
		}
		if end := after(text, letters[start:]); end > 0 {
			return end
		}
	}
	return 0
}

// strayed is the length of the part to cut off if the model began to repeat the
// last words, but left something out on the way. In that case even a single
// letter in common shows where it took up the end again.
func strayed(anchor, text string) int {
	asked, _ := plain(anchor)
	got, ends := plain(text)
	n := 0
	for n < min(len(asked), len(got)) && asked[n] == got[n] {
		n++
	}
	if n < sure {
		return 0
	}
	for i := n; i < len(asked); i++ {
		if strings.HasPrefix(got[n:], asked[i:]) {
			n += len(asked) - i
			break
		}
	}
	return ends[n-1]
}

// after finds letters in a text and returns where they end, or zero. A few
// letters can be there by chance. They count only at the start of the text, and
// not if it begins with a space: then the model has just gone on.
func after(text, letters string) int {
	if letters == "" || text == "" {
		return 0
	}
	found, ends := plain(text)
	i := strings.Index(found, letters)
	if i < 0 || len(letters) < sure && (i > 0 || text[0] == ' ') {
		return 0
	}
	return ends[i+len(letters)-1]
}

// plain leaves out spaces and the marks for bold and italics, which models
// don't repeat reliably. It also returns where each byte ended in the text.
func plain(text string) (string, []int) {
	letters := make([]byte, 0, len(text))
	ends := make([]int, 0, len(text))
	for i := range len(text) {
		if !strings.ContainsRune(" \n\t\r*_", rune(text[i])) {
			letters, ends = append(letters, text[i]), append(ends, i+1)
		}
	}
	return string(letters), ends
}

// spaceOnce keeps the space around the seam from being there twice.
func spaceOnce(said, text string) string {
	spaces := said[len(strings.TrimRightFunc(said, unicode.IsSpace)):]
	for i := range spaces {
		if rest, ok := strings.CutPrefix(text, spaces[i:]); ok {
			return rest
		}
	}
	if spaces != "" {
		return strings.TrimLeft(text, " ")
	}
	return text
}

// space separates two texts that have no words in common, if necessary.
func space(said, text string) string {
	before, _ := utf8.DecodeLastRuneInString(said)
	first, _ := utf8.DecodeRuneInString(text)
	if unicode.IsSpace(before) {
		return strings.TrimLeft(text, " ")
	}
	if unicode.IsLetter(before) && unicode.IsLetter(first) || strings.ContainsRune(".,;:!?", before) && !unicode.IsSpace(first) {
		return " " + text
	}
	if unicode.IsSymbol(before) && before == first { // "$" and "$100"
		return text[utf8.RuneLen(first):]
	}
	return text
}
