package chat

// Event is one step of an answer. Exactly one field is set.
//
// Text arrives in small pieces. Tool calls and thinking arrive whole: a
// provider can die in the middle of one, and half a tool call can't be taken
// back once the client has it, nor finished by another model.
type Event struct {
	Text     string
	ToolCall *ToolCall
	Thinking *Thinking
	Usage    *Usage
	Finish   Finish
	Working  bool // the model is busy with something that arrives later as a whole
}

// Finish says why an answer ended.
type Finish string

const (
	Stop      Finish = "stop"
	Length    Finish = "length"
	ToolCalls Finish = "tool_calls"
	Refused   Finish = "content_filter"
)

// Usage counts tokens. The four kinds of input don't overlap.
type Usage struct {
	Input          int `json:"input"`
	CacheRead      int `json:"cache_read"`
	CacheWrite     int `json:"cache_write"`
	CacheWriteLong int `json:"cache_write_long"` // kept for an hour or more, costs more
	Output         int `json:"output"`
}

// Plausible corrects counts that can't be true. Otherwise a provider that
// counts below zero would give a team money back.
func (u Usage) Plausible() Usage {
	for _, n := range []*int{&u.Input, &u.CacheRead, &u.CacheWrite, &u.CacheWriteLong, &u.Output} {
		*n = min(max(0, *n), 1e9)
	}
	return u
}

func (u Usage) AllInput() int { return u.Input + u.CacheRead + u.CacheWrite + u.CacheWriteLong }
func (u Usage) Total() int    { return u.AllInput() + u.Output }

func (u Usage) Plus(v Usage) Usage {
	return Usage{
		Input:          u.Input + v.Input,
		CacheRead:      u.CacheRead + v.CacheRead,
		CacheWrite:     u.CacheWrite + v.CacheWrite,
		CacheWriteLong: u.CacheWriteLong + v.CacheWriteLong,
		Output:         u.Output + v.Output,
	}
}
