package screens

import (
	"strings"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
)

// texts reads the localized texts of one screen from the presentation
// catalog (screens.<screen>.<key>). A missing key yields an empty string.
type texts struct {
	catalog *dbtmetrics.PresentationCatalog
	screen  string
	lang    string
}

func newTexts(catalog *dbtmetrics.PresentationCatalog, screenKey, lang string) texts {
	return texts{catalog: catalog, screen: screenKey, lang: lang}
}

func (t texts) text(key string) string {
	s, _ := t.catalog.ScreenText(t.screen, key, t.lang)
	return s
}

// fill returns the text with each "{name}" replaced; args are name, value pairs.
func (t texts) fill(key string, args ...string) string {
	s := t.text(key)
	for i := 0; i+1 < len(args); i += 2 {
		s = strings.ReplaceAll(s, "{"+args[i]+"}", args[i+1])
	}
	return s
}
