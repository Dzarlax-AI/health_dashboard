package conclusion

import (
	"math"
	"strconv"
	"strings"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
)

// NormCard announces a moved activity norm: up for a positive direction. The steps
// line appears only when the steps moved the same way: the norm is half energy.
func NormCard(since string, direction int, from, to *float64, lang string) *health.NormChange {
	key := "up"
	if direction < 0 {
		key = "down"
	}
	t, ok := dbtmetrics.Presentation().Conclusions.Norm[key]
	if !ok {
		return nil
	}
	card := &health.NormChange{Date: since, Direction: key, Title: t.Emoji + " " + t.Title.For(lang), Text: t.Text.For(lang)}
	if from != nil && to != nil && *from > 0 && (*to / *from - 1)*float64(direction) >= 0.05 {
		card.Steps = strings.NewReplacer("{from}", hundreds(*from, lang), "{to}", hundreds(*to, lang)).Replace(t.Steps.For(lang))
	}
	return card
}

// hundreds rounds to a hundred and groups thousands the way the language does.
func hundreds(v float64, lang string) string {
	n := int(math.Round(v/100)) * 100
	sep := map[string]string{"ru": "\u00a0", "sr": "."}[lang]
	if sep == "" {
		sep = ","
	}
	rest := []byte{byte('0' + n/100%10), '0', '0'}
	if n < 1000 {
		return string(rest)
	}
	return strconv.Itoa(n/1000) + sep + string(rest)
}
