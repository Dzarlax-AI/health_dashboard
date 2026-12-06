package explain

import (
	"strings"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
)

// The default catalog has two sources: the explanation-specific templates in
// builtinTexts and the metric presentation catalog (reader-facing names,
// state words, so-what sentences, actions and phrases, embedded from
// experiments/dbt_metrics/models/metric_presentation.yml). The Catalog
// interface is unchanged: presentation texts are addressed by keys of the
// form
//
//	presentation.name.<id>            presentation.short.<id>
//	presentation.state.<id>.<state>   presentation.so_what.<id>.<state>
//	presentation.finding.<id>         presentation.action.<action>
//	presentation.phrase.<phrase>
//
// where <state> is higher, lower or usual.
type layeredCatalog struct {
	base builtinCatalog
}

func (c layeredCatalog) Template(lang, key string) (string, bool) {
	rest, ok := strings.CutPrefix(key, "presentation.")
	if !ok {
		return c.base.Template(lang, key)
	}
	kind, arg, _ := strings.Cut(rest, ".")
	cat := dbtmetrics.Presentation()
	var text dbtmetrics.Localized
	switch kind {
	case "action":
		text = cat.Actions[arg]
	case "phrase":
		text = cat.Phrases[arg]
	default:
		id, state, _ := strings.Cut(arg, ".")
		entry, found := cat.Entry(id)
		if !found {
			return "", false
		}
		switch kind {
		case "name":
			text = entry.Name
		case "short":
			text = entry.ShortName
		case "finding":
			if entry.Templates != nil {
				text = entry.Templates.Finding
			}
		case "state":
			text = stateText(entry.StateWords, state)
		case "so_what":
			text = stateText(entry.SoWhat, state)
		}
	}
	if text.IsZero() {
		return "", false
	}
	return text.For(lang), true
}

func stateText(s *dbtmetrics.StateTexts, state string) dbtmetrics.Localized {
	if s == nil {
		return dbtmetrics.Localized{}
	}
	switch state {
	case "higher":
		return s.Higher
	case "lower":
		return s.Lower
	case "usual":
		return s.Usual
	}
	return dbtmetrics.Localized{}
}
