package ui

// translationsEn holds the English UI strings. The map is composed
// into the multi-language `translations` table in i18n.go. Missing
// keys in other languages fall back here via T().
var translationsEn = map[string]string{
	"recovery":                   "Recovery",
	"section_cardio_title":       "Cardio",
	"section_cardio_subtitle":    "RHR · HRV · VO2 · respiratory",
	"section_activity_title":     "Activity",
	"section_activity_subtitle":  "Steps · energy · exercise · distance",
	"section_recovery_title":     "Recovery",
	"section_recovery_subtitle":  "Sleep summary · HRV CV · wrist temp",
	"sleep_section":              "Sleep",
	"cat_heart":                  "Heart & Vitals",
	"cat_activity":               "Activity",
	"trend_readiness":            "Readiness",
	"catalog_variant_identifier": "Identifier: %s",
}
