package money

import (
	"testing"

	"github.com/anshumann7773/baton-llm-gateway/internal/chat"
)

func TestCost(t *testing.T) {
	prices := Prices{Input: 1, Output: 5, CacheRead: 0.1,
		Long: &LongPrices{Above: 1000, Prices: Prices{Input: 2, Output: 10}}}.Fill()
	for name, test := range map[string]struct {
		usage chat.Usage
		want  float64 // millionths of a dollar
	}{
		"plain":                 {chat.Usage{Input: 100, Output: 10}, 150},
		"cache":                 {chat.Usage{Input: 100, CacheRead: 100, CacheWrite: 100, CacheWriteLong: 100}, 100 + 10 + 125 + 200},
		"just short":            {chat.Usage{Input: 1000, Output: 10}, 1050},
		"long":                  {chat.Usage{Input: 1001, Output: 10}, 2102},
		"long because of cache": {chat.Usage{Input: 1, CacheRead: 1000}, 2002},
	} {
		if got := prices.Cost(test.usage); got != Dollars(test.want/1e6) {
			t.Errorf("%s: %v, want %v millionths", name, got, test.want)
		}
	}
}

// However a provider splits the input up, it can't cost more than was set aside.
func TestMostIsTheMost(t *testing.T) {
	prices := Prices{Input: 1, Output: 5, Long: &LongPrices{Above: 1000, Prices: Prices{Input: 2, Output: 10}}}.Fill()
	for _, input := range []int{10, 1000, 1001, 5000} {
		for _, used := range []int{input / 2, input} {
			for name, usage := range map[string]chat.Usage{
				"plain":   {Input: used},
				"read":    {CacheRead: used},
				"written": {CacheWrite: used},
				"mixed":   {Input: used / 2, CacheWrite: used - used/2},
				"long":    {CacheWriteLong: used},
			} {
				usage.Output = 100
				if cost, most := prices.Cost(usage), prices.Most(input, 100, name == "long"); cost > most {
					t.Errorf("%s: %d of %d tokens cost %v, more than %v", name, used, input, cost, most)
				}
			}
		}
	}
}
