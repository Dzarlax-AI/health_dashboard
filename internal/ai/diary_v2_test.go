package ai

import "testing"

func TestDiaryTextTranslatesV2Facts(t *testing.T) {
	for in, want := range map[string]string{
		"Daytime stress index by 14:00 is 40 of 100: the share of 6 rest hours (calm hours with few steps) with pulse above the personal rest baseline; above the personal usual level": "Дневной стресс к 14:00 — 40 из 100. Это доля из 6 часов покоя, когда пульс был выше твоего обычного уровня покоя. Это выше твоего обычного уровня.",
		"Daytime stress is preliminary by 14:00: 2 rest hours so far, the index needs at least 4":                                                                                       "Дневной стресс к 14:00 пока предварительный: часов покоя 2, для оценки нужно хотя бы 4.",
		"No daytime stress index: fewer than 4 rest hours":                                                                                                                              "Дневной стресс не оценивается: часов покоя меньше 4.",
		"Activity load by 14:00 is 55% of a usual whole day (steps and active energy so far against personal medians; 100 = a usual day, not capped)":                                   "Нагрузка активности к 14:00 — 55 % от обычного целого дня (шаги и активная энергия на сейчас против твоих медиан; 100 % — обычный день, верхней границы нет).",
		"Today the change was smaller than yesterday.":                                                                                                                                  "Сегодня изменение меньше вчерашнего.",
	} {
		if got := diaryText(in); got != want {
			t.Errorf("diaryText(%q) = %q, want %q", in, got, want)
		}
	}
}
