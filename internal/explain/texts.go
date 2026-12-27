package explain

import (
	"strconv"
	"strings"
)

// Languages served by the explanation operation, clamped like the UI's
// supportedLang().
const DefaultLang = "en"

// ClampLang returns q when it is a supported language, otherwise DefaultLang.
func ClampLang(q string) string {
	if q == "en" || q == "ru" || q == "sr" {
		return q
	}
	return DefaultLang
}

// Catalog resolves a localized template by language and key. The built-in
// catalog lives in code; a database-backed override can implement the same
// interface later without changing the wire contract. A missing key returns
// ok=false and the caller falls back to English, then to the key itself.
type Catalog interface {
	Template(lang, key string) (string, bool)
}

type builtinCatalog map[string]map[string]string

func (c builtinCatalog) Template(lang, key string) (string, bool) {
	v, ok := c[lang][key]
	return v, ok
}

// DefaultCatalog is the built-in en/ru/sr text catalog.
var DefaultCatalog Catalog = layeredCatalog{base: builtinTexts}

// Texts resolves templates for one language with an English fallback.
type Texts struct {
	cat  Catalog
	lang string
}

// NewTexts binds a catalog to a language (clamped).
func NewTexts(cat Catalog, lang string) Texts {
	if cat == nil {
		cat = DefaultCatalog
	}
	return Texts{cat: cat, lang: ClampLang(lang)}
}

// Lang is the effective language.
func (t Texts) Lang() string { return t.lang }

// Get returns the template for key.
func (t Texts) Get(key string) string {
	if v, ok := t.cat.Template(t.lang, key); ok {
		return v
	}
	if v, ok := t.cat.Template(DefaultLang, key); ok {
		return v
	}
	return key
}

// Has reports whether the language (or English) defines key.
func (t Texts) Has(key string) bool {
	if _, ok := t.cat.Template(t.lang, key); ok {
		return true
	}
	_, ok := t.cat.Template(DefaultLang, key)
	return ok
}

// Lookup returns prefix+"_"+code when defined, otherwise generic.
func (t Texts) Lookup(prefix, code, generic string) string {
	if code != "" && t.Has(prefix+"_"+code) {
		return t.Get(prefix + "_" + code)
	}
	return t.Get(generic)
}

// Fill substitutes {name} placeholders.
func (t Texts) Fill(key string, vals map[string]string) string {
	out := t.Get(key)
	for k, v := range vals {
		out = strings.ReplaceAll(out, "{"+k+"}", v)
	}
	return out
}

// Num formats a number for display only: fixed decimals, signed when asked,
// decimal comma for ru/sr. It never changes the value beyond rounding to the
// shown precision.
func (t Texts) Num(v float64, decimals int, signed bool) string {
	s := strconv.FormatFloat(v, 'f', decimals, 64)
	if strings.TrimLeft(strings.ReplaceAll(s, ".", ""), "-0") == "" {
		s = strings.TrimPrefix(s, "-") // never show -0.0
	} else if signed && !strings.HasPrefix(s, "-") {
		s = "+" + s
	}
	if t.lang != "en" {
		s = strings.Replace(s, ".", ",", 1)
	}
	return s
}

// Int formats an integer for display.
func (t Texts) Int(v int) string { return strconv.Itoa(v) }

var builtinTexts = builtinCatalog{
	"en": {
		"readiness.title":                            "Why recovery is {n} of 100",
		"readiness.title_no_score":                   "Why there is no recovery score today",
		"readiness.no_signals":                       "Not enough signals for a score: it needs at least two of HRV, resting heart rate and sleep. Your last score stays in view with its date.",
		"readiness.sleep_clip":                       "Sleep signal {raw}, limited to {clipped} so one night cannot swing the score. Penalties for duration and variability come on top.",
		"readiness.scale_note":                       "Scale from 0 to 100. 70 is your usual level: HRV, resting heart rate and sleep as usual. Above 70 means you have recovered better than usual, below 70 worse. It is an overall score: a strong signal can offset a weak one.",
		"readiness.base":                             "Base",
		"readiness.result":                           "Result",
		"readiness.cap_lead":                         "limit",
		"readiness.components":                       "Components",
		"readiness.caps":                             "Limits",
		"readiness.changes_yesterday":                "Vs yesterday: {a} → {b}",
		"readiness.changes_baseline":                 "Vs your usual: {a} → {b}",
		"score.baseline":                             "Usual",
		"panel.days":                                 "Days compared",
		"panel.cardio":                               "Heart and breathing",
		"panel.recent":                               "Latest readings, each with its own date.",
		"score.balance":                              "Energy balance",
		"score.no_activity":                          "Activity data has not arrived yet.",
		"score.previous":                             "Yesterday",
		"score.drain":                                "Energy used",
		"score.activity":                             "Activity",
		"score.heart":                                "Sustained heart load",
		"score.pending":                              "Waiting for data",
		"score.off":                                  "Not included",
		"score.rounded":                              "Values are rounded separately.",
		"readiness.no_change":                        "No notable changes.",
		"readiness.mover_absent_today":               "missing today",
		"readiness.mover_absent_before":              "was missing before",
		"readiness.rounding":                         "rounding and other",
		"readiness.neutral":                          "Not enough data to calculate the components, so the score stays at the neutral {n} of 100{caps}.",
		"readiness.neutral_caps":                     " (reduced by the limits below)",
		"readiness.comp_hrv":                         "HRV",
		"readiness.comp_rhr":                         "Resting heart rate",
		"readiness.comp_sleep":                       "Sleep",
		"readiness.comp_generic":                     "Metric",
		"readiness.cap_sleep_quality_low":            "low sleep quality",
		"readiness.cap_illness_suspicion_high":       "signs of possible illness",
		"readiness.cap_illness_suspicion_moderate":   "a hint of possible illness",
		"readiness.cap_stress_headline":              "body under strain",
		"readiness.cap_sleep_debt_headline":          "accumulated sleep debt",
		"readiness.cap_missing_same_day_evidence":    "not all of today’s data has arrived",
		"readiness.cap_hrv_provisional":              "HRV is still being confirmed",
		"readiness.cap_hrv_sparse":                   "too few HRV readings",
		"readiness.cap_generic":                      "limit",
		"readiness.reason_missing_same_day_evidence": "no data for today yet",
		"readiness.reason_insufficient_observations": "not enough history",
		"readiness.reason_generic":                   "no data",
		"readiness.limit_previous_day_unavailable":   "Yesterday’s score is not available for comparison.",
		"readiness.limit_baseline_unavailable":       "Not enough history to compare with your usual level.",
		"readiness.z_detail":                         "z = {z}",
		"readiness.baseline_label":                   "Usual {c}",
		"readiness.baseline_value":                   "{center} (±{spread}), n = {n}",
		"readiness.baseline_zero_spread":             "{center} (no spread), n = {n}",
		"readiness.baseline_insufficient":            "not enough history, n = {n}",
		"readiness.confidence":                       "Confidence",
		"readiness.confidence_final":                 "final",
		"readiness.confidence_provisional":           "provisional",
		"readiness.confidence_low":                   "low",
		"sleep.title":                                "Sleep duration compared with your usual",
		"sleep.duration":                             "Recorded",
		"sleep.usual":                                "Your usual",
		"sleep.nights":                               "Comparable nights",
		"sleep.window":                               "Window",
		"sleep.window_value":                         "{a} to {b}, excluding the wake date",
		"sleep.source":                               "Source",
		"sleep.vs_usual":                             "Vs your usual",
		"sleep.preliminary":                          "Preliminary record.",
		"sleep.unit_h":                               "h",
		"sleep.unit_min":                             "min",
		"sleep.status_no_night":                      "No night is recorded for this date.",
		"sleep.status_ineligible_night":              "This record does not qualify for comparison.",
		"sleep.status_insufficient_history":          "At least 10 comparable nights are needed.",
		"sleep.status_unavailable":                   "Comparison temporarily unavailable.",
		"sleep_need.title":                           "How much sleep you need",
		"sleep_need.basis_label":                     "Basis",
		"sleep_need.basis_goal":                      "Your sleep goal",
		"sleep_need.basis_usual":                     "Your usual sleep, from recent nights",
		"sleep_need.basis_none":                      "Not enough data yet",
		"sleep_need.goal":                            "Goal",
		"sleep_need.median":                          "Median of nights",
		"sleep_need.window_value":                    "{a} to {b}",
		"sleep_need.summary_goal":                    "Your sleep goal is {hours}.",
		"sleep_need.summary_usual":                   "{hours} a night is usual for you, the median of {n} comparable nights.",
		"sleep_need.summary_none":                    "Not enough data yet to work out how much sleep you need.",
		"sleep_need.unavailable":                     "Sleep need is not available yet: no published result for this date.",
		"summary.readiness_neutral":                  "Not enough data to rate yet, so the score is a neutral {n}.",
		"summary.readiness_capped":                   "Held down by: {reason}.",
		"summary.readiness_health_flag":              "Watch out: {reason}.",
		"summary.readiness_partial":                  "Some data has not arrived yet.",
		"summary.sleep_insufficient":                 "You slept {value}. There are too few nights to compare with your usual yet.",
		"summary.sleep_ineligible":                   "You slept {value}. This night can't be compared with your usual yet.",
		"readiness.z_label":                          "Distance from usual: {c}",
	},
	"ru": {
		"readiness.title":                            "Почему восстановление {n} из 100",
		"readiness.title_no_score":                   "Почему сегодня нет оценки восстановления",
		"readiness.no_signals":                       "Сигналов недостаточно для оценки: нужны минимум два из трёх — ВСР, пульс покоя и сон. Последняя оценка остаётся на виду с датой.",
		"readiness.sleep_clip":                       "Сигнал сна {raw}, ограничен до {clipped}, чтобы одна ночь не раскачивала оценку. Штрафы за длительность и разброс добавляются сверху.",
		"readiness.scale_note":                       "Шкала от 0 до 100. 70 — твой обычный уровень: ВСР, пульс покоя и сон как обычно. Выше 70 — восстановился лучше обычного, ниже — хуже. Это общая оценка: сильный показатель может перекрыть слабый.",
		"readiness.base":                             "Базово",
		"readiness.result":                           "Итог",
		"readiness.cap_lead":                         "ограничение",
		"readiness.components":                       "Компоненты",
		"readiness.caps":                             "Ограничения",
		"readiness.changes_yesterday":                "Со вчера: {a} → {b}",
		"readiness.changes_baseline":                 "К обычному: {a} → {b}",
		"score.baseline":                             "Обычно",
		"panel.days":                                 "Дней в сравнении",
		"panel.cardio":                               "Сердце и дыхание",
		"panel.recent":                               "Показатели измеряются с разной частотой. У каждого указана дата последней записи.",
		"score.balance":                              "Баланс энергии",
		"score.no_activity":                          "Данные об активности ещё не поступили.",
		"score.previous":                             "Вчера",
		"score.drain":                                "На что ушла энергия",
		"score.activity":                             "Активность",
		"score.heart":                                "Длительная нагрузка по пульсу",
		"score.pending":                              "Ждём данные",
		"score.off":                                  "Не учитывается",
		"score.rounded":                              "Значения округлены по отдельности.",
		"readiness.no_change":                        "Заметных изменений нет.",
		"readiness.mover_absent_today":               "нет сегодня",
		"readiness.mover_absent_before":              "раньше не было",
		"readiness.rounding":                         "округление и прочее",
		"readiness.neutral":                          "Данных пока мало, чтобы оценить показатели, поэтому оценка остаётся нейтральной: {n} из 100{caps}.",
		"readiness.neutral_caps":                     " (снижена ограничениями ниже)",
		"readiness.comp_hrv":                         "ВСР",
		"readiness.comp_rhr":                         "Пульс покоя",
		"readiness.comp_sleep":                       "Сон",
		"readiness.comp_generic":                     "Показатель",
		"readiness.cap_sleep_quality_low":            "сон низкого качества",
		"readiness.cap_illness_suspicion_high":       "признаки возможной болезни",
		"readiness.cap_illness_suspicion_moderate":   "намёк на возможную болезнь",
		"readiness.cap_stress_headline":              "организм под нагрузкой",
		"readiness.cap_sleep_debt_headline":          "накопленный недосып",
		"readiness.cap_missing_same_day_evidence":    "не все данные за сегодня получены",
		"readiness.cap_hrv_provisional":              "ВСР пока уточняется",
		"readiness.cap_hrv_sparse":                   "мало измерений ВСР",
		"readiness.cap_generic":                      "ограничение",
		"readiness.reason_missing_same_day_evidence": "за сегодня данных пока нет",
		"readiness.reason_insufficient_observations": "недостаточно истории",
		"readiness.reason_generic":                   "нет данных",
		"readiness.limit_previous_day_unavailable":   "Оценки за вчера нет, сравнить не с чем.",
		"readiness.limit_baseline_unavailable":       "Недостаточно истории для сравнения с обычным уровнем.",
		"readiness.z_detail":                         "z = {z}",
		"readiness.baseline_label":                   "Обычный уровень: {c}",
		"readiness.baseline_value":                   "{center} (±{spread}), n = {n}",
		"readiness.baseline_zero_spread":             "{center} (без разброса), n = {n}",
		"readiness.baseline_insufficient":            "недостаточно истории, n = {n}",
		"readiness.confidence":                       "Уверенность",
		"readiness.confidence_final":                 "окончательная",
		"readiness.confidence_provisional":           "предварительная",
		"readiness.confidence_low":                   "низкая",
		"sleep.title":                                "Длительность сна в сравнении с обычной",
		"sleep.duration":                             "Записано",
		"sleep.usual":                                "Обычно",
		"sleep.nights":                               "Сопоставимых ночей",
		"sleep.window":                               "Окно",
		"sleep.window_value":                         "с {a} до {b}, без даты пробуждения",
		"sleep.source":                               "Источник",
		"sleep.vs_usual":                             "К обычному",
		"sleep.preliminary":                          "Предварительная запись.",
		"sleep.unit_h":                               "ч",
		"sleep.unit_min":                             "мин",
		"sleep.status_no_night":                      "За эту дату нет подтверждённой записи ночи.",
		"sleep.status_ineligible_night":              "Эта запись пока не подходит для сравнения.",
		"sleep.status_insufficient_history":          "Нужно не менее 10 сопоставимых ночей.",
		"sleep.status_unavailable":                   "Сравнение временно недоступно.",
		"sleep_need.title":                           "Сколько сна нужно",
		"sleep_need.basis_label":                     "Основа",
		"sleep_need.basis_goal":                      "Цель сна",
		"sleep_need.basis_usual":                     "Обычный сон за последние ночи",
		"sleep_need.basis_none":                      "Пока недостаточно данных",
		"sleep_need.goal":                            "Цель",
		"sleep_need.median":                          "Медиана ночей",
		"sleep_need.window_value":                    "с {a} по {b}",
		"sleep_need.summary_goal":                    "Цель сна: {hours}.",
		"sleep_need.summary_usual":                   "Обычная потребность в сне: {hours} в ночь, медиана {n} сопоставимых ночей.",
		"sleep_need.summary_none":                    "Пока недостаточно данных, чтобы определить, сколько сна нужно.",
		"sleep_need.unavailable":                     "Потребность во сне пока недоступна: опубликованного результата за эту дату нет.",
		"summary.readiness_neutral":                  "Пока мало данных, чтобы оценить, поэтому оценка нейтральная: {n}.",
		"summary.readiness_capped":                   "Сдерживает: {reason}.",
		"summary.readiness_health_flag":              "Обрати внимание: {reason}.",
		"summary.readiness_partial":                  "Часть данных ещё не пришла.",
		"summary.sleep_insufficient":                 "Сон длился {value}. Ночей пока мало, чтобы сравнить с обычным.",
		"summary.sleep_ineligible":                   "Сон длился {value}. Эту ночь пока нельзя сравнить с обычной.",
		"readiness.z_label":                          "Отклонение от обычного: {c}",
	},
	"sr": {
		"readiness.title":                            "Zašto je oporavak {n} od 100",
		"readiness.title_no_score":                   "Zašto danas nema ocene oporavka",
		"readiness.no_signals":                       "Nema dovoljno signala za ocenu: potrebna su najmanje dva od HRV, pulsa u mirovanju i sna. Poslednja ocena ostaje vidljiva sa datumom.",
		"readiness.sleep_clip":                       "Signal sna {raw}, ograničen na {clipped} da jedna noć ne pomera ocenu. Kazne za trajanje i varijabilnost dodaju se povrh.",
		"readiness.scale_note":                       "Skala od 0 do 100. 70 je tvoj uobičajeni nivo: HRV, puls u mirovanju i san kao i obično. Iznad 70 znači da si se oporavio bolje nego obično, ispod 70 lošije. To je zbirna ocena: jak pokazatelj može da nadoknadi slab.",
		"readiness.base":                             "Osnova",
		"readiness.result":                           "Rezultat",
		"readiness.cap_lead":                         "ograničenje",
		"readiness.components":                       "Komponente",
		"readiness.caps":                             "Ograničenja",
		"readiness.changes_yesterday":                "U odnosu na juče: {a} → {b}",
		"readiness.changes_baseline":                 "U odnosu na uobičajeno: {a} → {b}",
		"score.baseline":                             "Uobičajeno",
		"panel.days":                                 "Broj dana za poređenje",
		"panel.cardio":                               "Srce i disanje",
		"panel.recent":                               "Poslednja merenja sa datumom za svaki pokazatelj.",
		"score.balance":                              "Bilans energije",
		"score.no_activity":                          "Podaci o aktivnosti još nisu stigli.",
		"score.previous":                             "Juče",
		"score.drain":                                "Potrošnja energije",
		"score.activity":                             "Aktivnost",
		"score.heart":                                "Duže opterećenje prema pulsu",
		"score.pending":                              "Čekamo podatke",
		"score.off":                                  "Nije uključeno",
		"score.rounded":                              "Vrednosti su zasebno zaokružene.",
		"readiness.no_change":                        "Nema značajnih promena.",
		"readiness.mover_absent_today":               "nema danas",
		"readiness.mover_absent_before":              "ranije nije bilo",
		"readiness.rounding":                         "zaokruživanje i ostalo",
		"readiness.neutral":                          "Još nema dovoljno podataka za ocenu pokazatelja, pa ocena ostaje neutralna: {n} od 100{caps}.",
		"readiness.neutral_caps":                     " (smanjeno ograničenjima ispod)",
		"readiness.comp_hrv":                         "HRV",
		"readiness.comp_rhr":                         "Puls u mirovanju",
		"readiness.comp_sleep":                       "San",
		"readiness.comp_generic":                     "Pokazatelj",
		"readiness.cap_sleep_quality_low":            "san lošeg kvaliteta",
		"readiness.cap_illness_suspicion_high":       "znaci moguće bolesti",
		"readiness.cap_illness_suspicion_moderate":   "nagoveštaj moguće bolesti",
		"readiness.cap_stress_headline":              "telo pod opterećenjem",
		"readiness.cap_sleep_debt_headline":          "nakupljen nedostatak sna",
		"readiness.cap_missing_same_day_evidence":    "nisu stigli svi današnji podaci",
		"readiness.cap_hrv_provisional":              "HRV se još potvrđuje",
		"readiness.cap_hrv_sparse":                   "premalo merenja HRV",
		"readiness.cap_generic":                      "ograničenje",
		"readiness.reason_missing_same_day_evidence": "za danas još nema podataka",
		"readiness.reason_insufficient_observations": "nedovoljno istorije",
		"readiness.reason_generic":                   "nema podataka",
		"readiness.limit_previous_day_unavailable":   "Nema ocene za juče, nema sa čim da se poredi.",
		"readiness.limit_baseline_unavailable":       "Nedovoljno istorije za poređenje sa uobičajenim nivoom.",
		"readiness.z_detail":                         "z = {z}",
		"readiness.baseline_label":                   "Uobičajeni nivo: {c}",
		"readiness.baseline_value":                   "{center} (±{spread}), n = {n}",
		"readiness.baseline_zero_spread":             "{center} (bez raspona), n = {n}",
		"readiness.baseline_insufficient":            "nedovoljno istorije, n = {n}",
		"readiness.confidence":                       "Pouzdanost",
		"readiness.confidence_final":                 "konačna",
		"readiness.confidence_provisional":           "preliminarna",
		"readiness.confidence_low":                   "niska",
		"sleep.title":                                "Trajanje sna u odnosu na uobičajeno",
		"sleep.duration":                             "Zabeleženo",
		"sleep.usual":                                "Uobičajeno",
		"sleep.nights":                               "Uporedivih noći",
		"sleep.window":                               "Period",
		"sleep.window_value":                         "od {a} do {b}, bez datuma buđenja",
		"sleep.source":                               "Izvor",
		"sleep.vs_usual":                             "U odnosu na uobičajeno",
		"sleep.preliminary":                          "Preliminarni zapis.",
		"sleep.unit_h":                               "h",
		"sleep.unit_min":                             "min",
		"sleep.status_no_night":                      "Nema potvrđenog zapisa za ovaj datum.",
		"sleep.status_ineligible_night":              "Ovaj zapis nije pogodan za poređenje.",
		"sleep.status_insufficient_history":          "Potrebno je najmanje 10 uporedivih noći.",
		"sleep.status_unavailable":                   "Poređenje je privremeno nedostupno.",
		"sleep_need.title":                           "Koliko sna je potrebno",
		"sleep_need.basis_label":                     "Osnova",
		"sleep_need.basis_goal":                      "Cilj sna",
		"sleep_need.basis_usual":                     "Uobičajen san, prema nedavnim noćima",
		"sleep_need.basis_none":                      "Još nema dovoljno podataka",
		"sleep_need.goal":                            "Cilj",
		"sleep_need.median":                          "Medijana noći",
		"sleep_need.window_value":                    "od {a} do {b}",
		"sleep_need.summary_goal":                    "Cilj sna: {hours}.",
		"sleep_need.summary_usual":                   "Uobičajena potreba za snom: {hours} po noći, medijana {n} uporedivih noći.",
		"sleep_need.summary_none":                    "Još nema dovoljno podataka da se utvrdi koliko sna je potrebno.",
		"sleep_need.unavailable":                     "Potreba za snom još nije dostupna: nema objavljenog rezultata za ovaj datum.",
		"summary.readiness_neutral":                  "Još nema dovoljno podataka za ocenu, pa je ocena neutralna: {n}.",
		"summary.readiness_capped":                   "Smanjuje: {reason}.",
		"summary.readiness_health_flag":              "Obrati pažnju: {reason}.",
		"summary.readiness_partial":                  "Deo podataka još nije stigao.",
		"summary.sleep_insufficient":                 "San je trajao {value}. Noći je još malo za poređenje sa uobičajenim.",
		"summary.sleep_ineligible":                   "San je trajao {value}. Ova noć se još ne može porediti sa uobičajenom.",
		"readiness.z_label":                          "Odstupanje od uobičajenog: {c}",
	},
}
