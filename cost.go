package nobrain

import (
	"fmt"
	"strings"
)

// prices are USD per million tokens (input, cached input, output), matched by
// model-name prefix. ponytail: approximate list prices; set "pricing" in the
// config for exact ones.
var prices = []struct {
	prefix string
	Pricing
}{
	{"claude-opus", Pricing{15, 1.5, 75}},
	{"claude-sonnet", Pricing{3, 0.3, 15}},
	{"claude-haiku", Pricing{1, 0.1, 5}},
	{"gpt-4o-mini", Pricing{0.15, 0.075, 0.6}},
	{"gpt-4o", Pricing{2.5, 1.25, 10}},
}

func (c Config) priceOf() (Pricing, bool) {
	if c.Pricing != nil {
		return *c.Pricing, true
	}
	for _, p := range prices {
		if strings.HasPrefix(c.Model, p.prefix) {
			return p.Pricing, true
		}
	}
	return Pricing{}, false
}

func commas(n int) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// Footer is the line appended after every turn.
func Footer(turn, ctx int, window *int, in, cached, out int, cost float64, costKnown bool, elapsedMin float64, tps float64) string {
	w := ""
	if window != nil {
		w = " / " + commas(*window)
	}
	c := ""
	if costKnown {
		c = fmt.Sprintf(" | $%.2f", cost)
	}
	s := ""
	if tps > 0 {
		s = fmt.Sprintf(" | %.1f tok/s", tps)
	}
	return fmt.Sprintf("[harness] turn %d | context %s%s tokens | total in %s (cached %s) out %s%s%s | %.1f min elapsed",
		turn, commas(ctx), w, commas(in), commas(cached), commas(out), c, s, elapsedMin)
}
