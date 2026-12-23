package notify

import "health-receiver/internal/storage"

// DaytimeRuleSettingPrefix prefixes the per-rule toggle key in settings.
const DaytimeRuleSettingPrefix = "daytime_rule_"

// DaytimeRuleLangText is the reader-facing copy of one rule in one language.
type DaytimeRuleLangText struct {
	Title       string
	Description string
}

// DaytimeRule describes one daytime notification rule that has its own
// switch. ID is the public toggle id served to clients; InternalRule is the
// name stored in proactive_events and must never change. Adding a rule to
// DaytimeRules is the only step needed for clients to show its switch.
type DaytimeRule struct {
	ID           string
	InternalRule string
	Default      bool
	Text         map[string]DaytimeRuleLangText // keys: en, ru, sr
}

// DaytimeRules is the ordered catalog of daytime rules with a switch.
var DaytimeRules = []DaytimeRule{
	{
		ID:           "sleep_analysis_update",
		InternalRule: daytimeSleepAnalysisRule,
		Default:      true,
		Text: map[string]DaytimeRuleLangText{
			"en": {"Sleep analysis update", "When the night's data is fully counted and what we say about your sleep changes."},
			"ru": {"Обновление анализа сна", "Когда ночь досчиталась и вывод о сне изменился."},
			"sr": {"Ažuriranje analize sna", "Kada se noć do kraja izračuna i zaključak o snu promeni."},
		},
	},
	{
		ID:           "verdict_change",
		InternalRule: daytimeGuidanceRule,
		Default:      true,
		Text: map[string]DaytimeRuleLangText{
			"en": {"Change of today's advice", "When new sleep data changes what we advise for today."},
			"ru": {"Смена рекомендации на день", "Когда новые данные о сне меняют рекомендацию на сегодня."},
			"sr": {"Promena preporuke za dan", "Kada novi podaci o snu promene preporuku za danas."},
		},
	},
	{
		ID:           "illness_signal",
		InternalRule: daytimeIllnessRule,
		// On for every profile since 2026-12-17 (owner decision); a profile can
		// still switch it off.
		Default: true,
		Text: map[string]DaytimeRuleLangText{
			"en": {"Signs your body needs rest", "When several measures differ from your usual for two days in a row."},
			"ru": {"Признаки, что нужен отдых", "Когда несколько показателей два дня подряд отличаются от обычного."},
			"sr": {"Znaci da je potreban odmor", "Kada nekoliko pokazatelja dva dana zaredom odstupa od uobičajenog."},
		},
	},
	{
		ID:           oxygenDropHeldRule,
		InternalRule: oxygenDropHeldRule,
		Default:      true,
		Text: map[string]DaytimeRuleLangText{
			"en": {"Low blood oxygen", "When two readings in a row are under 92%. Comes at any time of day."},
			"ru": {"Низкий кислород", "Когда два замера подряд ниже 92 %. Приходит в любое время суток."},
			"sr": {"Nizak kiseonik", "Kada su dva merenja zaredom ispod 92%. Stiže u bilo koje doba dana."},
		},
	},
	{
		ID:           oxygenDropSingleRule,
		InternalRule: oxygenDropSingleRule,
		// Off: on some wrists a sensor error reads under 90 % every few days.
		Default: false,
		Text: map[string]DaytimeRuleLangText{
			"en": {"Every very low oxygen reading", "When even one reading is under 90%. It is often a sensor error."},
			"ru": {"Каждый очень низкий замер кислорода", "Когда хотя бы один замер ниже 90 %. Часто это ошибка датчика."},
			"sr": {"Svako veoma nisko merenje kiseonika", "Kada je makar jedno merenje ispod 90%. Često je to greška senzora."},
		},
	},
	{
		ID:           storage.NormGrowthNudge,
		InternalRule: storage.NormGrowthNudge,
		Default:      true,
		Text: map[string]DaytimeRuleLangText{
			"en": {"Activity norm", "When your usual level of activity goes up."},
			"ru": {"Норма активности", "Когда твоя привычная активность растёт."},
			"sr": {"Norma aktivnosti", "Kada se tvoj uobičajeni nivo aktivnosti poveća."},
		},
	},
}

// LookupDaytimeRule returns the catalog entry for a public toggle id.
func LookupDaytimeRule(id string) (DaytimeRule, bool) {
	for _, rule := range DaytimeRules {
		if rule.ID == id {
			return rule, true
		}
	}
	return DaytimeRule{}, false
}

// DaytimeRuleSettingKey is the settings key that stores the toggle for id.
func DaytimeRuleSettingKey(id string) string { return DaytimeRuleSettingPrefix + id }

// DaytimeRuleEnabled reports a rule's own switch. A missing or unreadable
// value yields the rule default. The global daytime switch is checked
// separately by the caller.
func DaytimeRuleEnabled(db *storage.DB, rule DaytimeRule) bool {
	if db == nil {
		return rule.Default
	}
	return rule.enabled(db.GetSetting(DaytimeRuleSettingKey(rule.ID), ""))
}

func (rule DaytimeRule) enabled(value string) bool {
	switch value {
	case "true":
		return true
	case "false":
		return false
	}
	return rule.Default
}

func daytimeRuleByInternal(internal string) DaytimeRule {
	for _, rule := range DaytimeRules {
		if rule.InternalRule == internal {
			return rule
		}
	}
	return DaytimeRule{Default: true}
}

// DaytimeRuleText returns the copy for lang, falling back to English.
func (r DaytimeRule) DaytimeRuleText(lang string) DaytimeRuleLangText {
	if t, ok := r.Text[lang]; ok {
		return t
	}
	return r.Text["en"]
}
