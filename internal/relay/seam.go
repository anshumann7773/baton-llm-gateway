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

// patience is how many bytes the seam holds back before it takes what it has.
const patience = 3 * anchorLength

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
	if s.stage == looking {
		if rest, ok := s.asAsked(); ok {
			s.stage, s.held = open, ""
			return rest
		}
	}
	if s.stage == looking && !s.look() {
		return ""
	}
	if s.stage == found && strings.TrimSpace(s.held) == "" {
		return "" // how many spaces there will be decides which of them are new
	}
	return s.flush()
}

// asAsked returns what follows the last words, if they were repeated exactly.
func (s *seam) asAsked() (string, bool) {
	i := strings.Index(s.held, s.anchor)
	letters, _ := plain(s.anchor)
	if i < 0 || i > 0 && len(letters) < sure {
		return "", false
	}
	return s.held[i+len(s.anchor):], true
}

// look searches for the last words, and returns false if more text is needed.
func (s *seam) look() bool {
	letters, _ := plain(s.anchor)
	if end := after(s.held, letters); end > 0 {
		words := strings.TrimRight(s.anchor, unspoken)
		if i := strings.LastIndex(s.held, words); i >= 0 && strings.HasPrefix(s.anchor, s.held[i:]) {
			return false // the marks and spaces at the end may still come
		}
		s.held, s.stage = s.held[end:], found
		return true
	}
	if len(letters) < sure { // so few turn up anywhere, so they count only at the start
		held, _ := plain(s.held)
		return len(held) >= len(letters) && len(s.held) >= len(s.anchor)
	}
	return len(s.held) >= patience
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
	return once(s.said, text)
}

// repeated is the length of the part of text to cut off, because it ends with
// words that said ends with too. If there are only a few letters, they have to
// be whole words of said: "The wo" goes on with "world", but "The" has nothing in
// common with "hero".
func repeated(said, text string) int {
	letters, ends := plain(said)
	text = text[:min(len(text), 2*patience)]
	for n := min(len(letters), len(text), patience); n >= 2; n-- {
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
	for n > 0 && n < len(got) && !utf8.RuneStart(got[n]) {
		n-- // two different characters may begin with the same byte
	}
	if n < sure {
		return 0
	}
	for i := n; i < len(asked); i++ {
		if utf8.RuneStart(asked[i]) && strings.HasPrefix(got[n:], asked[i:]) {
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

// unspoken are spaces and the marks for bold and italics. Models don't repeat
// them reliably.
const unspoken = " \n\t\r*_"

// plain leaves out what is unspoken. It also returns where each byte ended in the text.
func plain(text string) (string, []int) {
	letters := make([]byte, 0, len(text))
	ends := make([]int, 0, len(text))
	for i := range len(text) {
		if strings.IndexByte(unspoken, text[i]) < 0 {
			letters, ends = append(letters, text[i]), append(ends, i+1)
		}
	}
	return string(letters), ends
}

// once keeps marks and spaces around the seam from being there twice.
func once(said, text string) string {
	if marks := strings.TrimSpace(said[len(strings.TrimRight(said, unspoken)):]); marks != "" {
		if rest, ok := strings.CutPrefix(strings.TrimLeft(text, " "), marks); ok {
			text = rest
		}
	}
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

// space separates two texts that have no words in common, if necessary. Some
// languages put no spaces between words.
func space(said, text string) string {
	before, _ := utf8.DecodeLastRuneInString(said)
	first, _ := utf8.DecodeRuneInString(text)
	if unicode.IsSpace(before) {
		return strings.TrimLeft(text, " ")
	}
	word := unicode.IsLetter(before) || unicode.IsMark(before)
	if word && unicode.IsLetter(first) && !unicode.In(first, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Thai) ||
		strings.ContainsRune(".,;:!?", before) && !unicode.IsSpace(first) {
		return " " + text
	}
	if unicode.IsDigit(before) && unicode.IsUpper(first) {
		return " " + text
	}
	if unicode.IsSymbol(before) && before == first { // "$" and "$100"
		return text[utf8.RuneLen(first):]
	}
	return text
}
