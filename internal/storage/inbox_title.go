package storage

import "health-receiver/internal/conclusion"

// NormGrowthNudge identifies the activity card within the existing nudge kind.
const NormGrowthNudge = "norm_growth"

// ReportInboxTitle is the inbox card title for a report-backed item. The API
// feed and the push text share it so the two never disagree.
func ReportInboxTitle(kind, fallbackReason, lang string) string {
	switch kind {
	case InboxKindMorningReport:
		switch lang {
		case "ru":
			return "Утренний отчёт"
		case "sr":
			return "Jutarnji izveštaj"
		default:
			return "Morning Report"
		}
	case InboxKindEveningReport:
		switch lang {
		case "ru":
			return "Вечерний отчёт"
		case "sr":
			return "Večernji izveštaj"
		default:
			return "Evening Report"
		}
	case InboxKindSleepUpdate:
		switch lang {
		case "ru":
			return "Обновлённый анализ сна"
		case "sr":
			return "Ažurirana analiza sna"
		default:
			return "Updated Sleep Analysis"
		}
	case InboxKindGuidanceChange:
		switch lang {
		case "ru":
			return "Рекомендация изменилась"
		case "sr":
			return "Preporuka je promenjena"
		default:
			return "Guidance Updated"
		}
	case InboxKindWeeklyDigest:
		switch lang {
		case "ru":
			return "Еженедельный дайджест"
		case "sr":
			return "Nedeljni pregled"
		default:
			return "Weekly Digest"
		}
	case InboxKindNudge:
		switch fallbackReason {
		case NormGrowthNudge:
			if card := conclusion.NormCard("", 1, nil, nil, lang); card != nil {
				return card.Title
			}
			return kind
		case OxygenDropNudge:
			switch lang {
			case "ru":
				return "Низкий кислород"
			case "sr":
				return "Nizak kiseonik"
			default:
				return "Low blood oxygen"
			}
		case "illness_signal":
			switch lang {
			case "ru":
				return "Похоже, организму нужен отдых"
			case "sr":
				return "Izgleda da telu treba odmor"
			default:
				return "Your body may need rest"
			}
		case "energy_backfill":
			switch lang {
			case "ru":
				return "Калибровка Energy Bank"
			case "sr":
				return "Kalibracija Energy Bank-a"
			default:
				return "Energy Bank Calibration"
			}
		case "stress_validation_validated":
			switch lang {
			case "ru":
				return "Валидация стресса завершена"
			case "sr":
				return "Validacija stresa završena"
			default:
				return "Stress Validation Ready"
			}
		default:
			switch lang {
			case "ru":
				return "Рекомендация"
			case "sr":
				return "Preporuka"
			default:
				return "Health Note"
			}
		}
	default:
		return kind
	}
}
