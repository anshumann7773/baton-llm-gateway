// Package money counts dollars in whole billionths, so that adding up millions
// of tiny amounts loses nothing.
package money

import (
	"fmt"
	"math"

	"github.com/anshumann7773/baton-llm-gateway/internal/chat"
)

type Nano int64

const Dollar Nano = 1_000_000_000

func Dollars(d float64) Nano { return Nano(math.Round(d * float64(Dollar))) }

func (n Nano) Dollars() float64 { return float64(n) / float64(Dollar) }

func (n Nano) String() string {
	if n != 0 && n > -Dollar/100 && n < Dollar/100 {
		return fmt.Sprintf("$%.6f", n.Dollars())
	}
	return fmt.Sprintf("$%.2f", n.Dollars())
}

// Prices are in dollars per million tokens, as providers list them. A dollar
// per million is a thousand nanodollars per token.
type Prices struct {
	Input          float64 `yaml:"input"`
	Output         float64 `yaml:"output"`
	CacheRead      float64 `yaml:"cache_read"`
	CacheWrite     float64 `yaml:"cache_write"`
	CacheWriteLong float64 `yaml:"cache_write_long"`

	// Long is set if long requests have prices of their own.
	Long *LongPrices `yaml:"long"`
}

// LongPrices hold for the whole request, output too, if its input has more
// tokens than Above.
type LongPrices struct {
	Above  int `yaml:"above"`
	Prices `yaml:",inline"`
}

// Negative tells whether any price is below zero.
func (p Prices) Negative() bool {
	return min(p.Input, p.Output, p.CacheRead, p.CacheWrite, p.CacheWriteLong) < 0 || p.Long != nil && p.Long.Negative()
}

// forInput returns the prices for a request with that much input.
func (p Prices) forInput(tokens int) Prices {
	if p.Long != nil && tokens > p.Long.Above {
		return p.Long.Prices
	}
	return p
}

// Fill sets the cache prices that aren't given to the usual multiples of the
// input price.
func (p Prices) Fill() Prices {
	set := func(price *float64, value float64) {
		if *price == 0 {
			*price = value
		}
	}
	set(&p.CacheRead, p.Input) // no discount unless one is configured
	set(&p.CacheWrite, p.Input*1.25)
	set(&p.CacheWriteLong, p.Input*2)
	if p.Long != nil {
		p.Long = &LongPrices{Above: p.Long.Above, Prices: p.Long.Fill()}
	}
	return p
}

func (p Prices) Cost(u chat.Usage) Nano {
	p = p.forInput(u.AllInput())
	perMillion := float64(u.Input)*p.Input + float64(u.CacheRead)*p.CacheRead +
		float64(u.CacheWrite)*p.CacheWrite + float64(u.CacheWriteLong)*p.CacheWriteLong +
		float64(u.Output)*p.Output
	return Nano(math.Round(perMillion * 1000))
}

// Most is what a request can cost at worst. OpenAI writes to its cache without
// being asked, so that is always possible.
func (p Prices) Most(input, output int, longCache bool) Nano {
	p = p.forInput(input)
	price := max(p.Input, p.CacheWrite)
	if longCache {
		price = max(price, p.CacheWriteLong)
	}
	return Nano(math.Ceil((float64(input)*price + float64(output)*p.Output) * 1000))
}
