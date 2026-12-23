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
	return p
}

func (p Prices) Cost(u chat.Usage) Nano {
	perMillion := float64(u.Input)*p.Input + float64(u.CacheRead)*p.CacheRead +
		float64(u.CacheWrite)*p.CacheWrite + float64(u.CacheWriteLong)*p.CacheWriteLong +
		float64(u.Output)*p.Output
	return Nano(math.Round(perMillion * 1000))
}

// Most is what a request can cost at worst.
func (p Prices) Most(input, output int, caches bool) Nano {
	price := p.Input
	if caches {
		price = max(p.Input, p.CacheWrite, p.CacheWriteLong)
	}
	return Nano(math.Ceil((float64(input)*price + float64(output)*p.Output) * 1000))
}
