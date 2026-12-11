package explain

// Texts of readiness formula 5, which reads the night of the date: heart rate in sleep and HRV in sleep
// against the nights of the last 30 days. They extend builtinTexts. A missing night or a still-gathering
// baseline is stated as a plain fact; nothing here warns about the amount of data (an HRV from three
// samples is a normal night value and has no text at all).
func init() {
	for lang, texts := range nightTexts {
		for k, v := range texts {
			if _, dup := builtinTexts[lang][k]; dup {
				panic("explain: duplicate text key " + k)
			}
			builtinTexts[lang][k] = v
		}
	}
}

var nightTexts = builtinCatalog{
	"en": {
		"readiness.comp_hrv_night":             "HRV in sleep",
		"readiness.comp_rhr_night":             "Heart rate in sleep",
		"readiness.no_signals_night":           "Not enough signals for a score: it needs at least two of HRV in sleep, heart rate in sleep and sleep. Your last score stays in view with its date.",
		"readiness.scale_note_night":           "Scale from 0 to 100. 70 is your usual level: HRV and heart rate in sleep, and sleep, as usual. Above 70 means you have recovered better than usual, below 70 worse. It is an overall score: a strong signal can offset a weak one.",
		"readiness.basis_partial":              "based on {used} of {total}",
		"readiness.reason_missing_night_value": "no value for this night",
		"readiness.reason_night_baseline":      "your usual level is still being built from nights",
		"readiness.reason_stale_baseline":      "your usual level is from older nights; it is renewed after a few new nights",
		"readiness.window_night":               "over the night",
		"readiness.window_7n":                  "last 7 nights",
		"readiness.window_nights_8_30":         "nights 8 to 30 days back",
		"readiness.window_days_8_30":           "days 8 to 30 days back",
		"readiness.input_label":                "{c}: {w}",
		"readiness.input_n":                    "n = {n}",
		"readiness.latest_night_hr":            "Heart rate in sleep on {date}: {value}",
		"readiness.latest_night_hrv":           "HRV in sleep on {date}: {value}",
		"summary.readiness_partial_night":      "The score uses the signals that are there; the missing one is left out.",
		"vital.title_night":                    "{name}, last night",
		"vital.today_night":                    "Last night",
		"vital.recent_night":                   "Average of the last 7 nights",
		"vital.days_night":                     "Nights used for your usual",
		"vital.readings_night":                 "Readings last night",
		"vital.note_history_night":             "There are not enough nights yet to know what is usual for you.",
		"vital.status_no_reading_night":        "No value for this night.",
	},
	"ru": {
		"readiness.comp_hrv_night":             "ВСР во сне",
		"readiness.comp_rhr_night":             "Пульс во сне",
		"readiness.no_signals_night":           "Сигналов недостаточно для оценки: нужны минимум два из трёх — ВСР во сне, пульс во сне и сон. Последняя оценка остаётся на виду с датой.",
		"readiness.scale_note_night":           "Шкала от 0 до 100. 70 — твой обычный уровень: ВСР и пульс во сне и сон как обычно. Выше 70 — восстановился лучше обычного, ниже — хуже. Это общая оценка: сильный показатель может перекрыть слабый.",
		"readiness.basis_partial":              "по {used} из {total}",
		"readiness.reason_missing_night_value": "за эту ночь значения нет",
		"readiness.reason_night_baseline":      "обычный уровень ещё набирается по ночам",
		"readiness.reason_stale_baseline":      "обычный уровень собран по давним ночам; он обновится после нескольких новых ночей",
		"readiness.window_night":               "за ночь",
		"readiness.window_7n":                  "последние 7 ночей",
		"readiness.window_nights_8_30":         "ночи 8–30 дней назад",
		"readiness.window_days_8_30":           "дни 8–30 дней назад",
		"readiness.input_label":                "{c}: {w}",
		"readiness.input_n":                    "n = {n}",
		"readiness.latest_night_hr":            "Пульс во сне за {date}: {value}",
		"readiness.latest_night_hrv":           "ВСР во сне за {date}: {value}",
		"summary.readiness_partial_night":      "Оценка посчитана по тем показателям, что есть; недостающий просто не учитывается.",
		"vital.title_night":                    "{name} за ночь",
		"vital.today_night":                    "Эта ночь",
		"vital.recent_night":                   "В среднем за последние 7 ночей",
		"vital.days_night":                     "Ночей для обычного уровня",
		"vital.readings_night":                 "Измерений за ночь",
		"vital.note_history_night":             "Ночей пока мало, чтобы понять, что для тебя обычно.",
		"vital.status_no_reading_night":        "За эту ночь значения нет.",
	},
	"sr": {
		"readiness.comp_hrv_night":             "HRV u snu",
		"readiness.comp_rhr_night":             "Puls u snu",
		"readiness.no_signals_night":           "Nema dovoljno signala za ocenu: potrebna su najmanje dva od HRV u snu, pulsa u snu i sna. Poslednja ocena ostaje vidljiva sa datumom.",
		"readiness.scale_note_night":           "Skala od 0 do 100. 70 je tvoj uobičajeni nivo: HRV i puls u snu i san kao i obično. Iznad 70 znači da si se oporavio bolje nego obično, ispod 70 lošije. To je zbirna ocena: jak pokazatelj može da nadoknadi slab.",
		"readiness.basis_partial":              "na osnovu {used} od {total}",
		"readiness.reason_missing_night_value": "za ovu noć nema vrednosti",
		"readiness.reason_night_baseline":      "uobičajeni nivo se još gradi iz noći",
		"readiness.reason_stale_baseline":      "uobičajeni nivo je iz starijih noći; obnoviće se posle nekoliko novih noći",
		"readiness.window_night":               "tokom noći",
		"readiness.window_7n":                  "poslednjih 7 noći",
		"readiness.window_nights_8_30":         "noći od pre 8 do 30 dana",
		"readiness.window_days_8_30":           "dani od pre 8 do 30 dana",
		"readiness.input_label":                "{c}: {w}",
		"readiness.input_n":                    "n = {n}",
		"readiness.latest_night_hr":            "Puls u snu {date}: {value}",
		"readiness.latest_night_hrv":           "HRV u snu {date}: {value}",
		"summary.readiness_partial_night":      "Ocena je izračunata iz dostupnih pokazatelja; onaj koji nedostaje se jednostavno ne računa.",
		"vital.title_night":                    "{name} u poslednjoj noći",
		"vital.today_night":                    "Poslednja noć",
		"vital.recent_night":                   "Prosek poslednjih 7 noći",
		"vital.days_night":                     "Noći za uobičajeni nivo",
		"vital.readings_night":                 "Merenja u noći",
		"vital.note_history_night":             "Još nema dovoljno noći da se zna šta je za tebe uobičajeno.",
		"vital.status_no_reading_night":        "Za ovu noć nema vrednosti.",
	},
}
