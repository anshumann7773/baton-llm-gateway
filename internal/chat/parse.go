package chat

import (
	"encoding/json"
	"errors"
)

func (r *Request) check() error {
	switch {
	case r.Route == "":
		return errors.New("model is missing")
	case len(r.Messages) == 0:
		return errors.New("messages is empty")
	case r.MaxTokens < 0:
		return errors.New("max_tokens must be positive")
	}
	return nil
}

// appendMessage joins results of several tools into one message. OpenAI sends
// one message for each, Anthropic wants them together.
func appendMessage(all []Message, m Message) []Message {
	if last := len(all) - 1; last >= 0 && onlyToolResults(all[last]) && onlyToolResults(m) {
		all[last].Parts = append(all[last].Parts, m.Parts...)
		return all
	}
	return append(all, m)
}

func onlyToolResults(m Message) bool {
	for _, p := range m.Parts {
		if p.ToolResult == nil {
			return false
		}
	}
	return len(m.Parts) > 0
}

func unknownFields(body []byte, known []string) map[string]json.RawMessage {
	var all map[string]json.RawMessage
	json.Unmarshal(body, &all)
	for _, name := range known {
		delete(all, name)
	}
	return all
}

func oneOrMany(raw json.RawMessage) ([]string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var one string
	if json.Unmarshal(raw, &one) == nil {
		return []string{one}, nil
	}
	var many []string
	if json.Unmarshal(raw, &many) != nil {
		return nil, errors.New("must be a text or a list of texts")
	}
	return many, nil
}
