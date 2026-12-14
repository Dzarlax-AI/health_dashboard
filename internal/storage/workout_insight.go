package storage

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
)

// Never forward free-form imported names or identifiers to the provider.
var workoutLabels = map[string][3]string{
	"Tennis":                           {"Tennis", "Теннис", "Tenis"},
	"Indoor Run":                       {"Indoor run", "Бег в помещении", "Trčanje unutra"},
	"Outdoor Run":                      {"Outdoor run", "Бег на улице", "Trčanje napolju"},
	"Walking":                          {"Walking", "Ходьба", "Hodanje"},
	"Hiking":                           {"Hiking", "Поход", "Planinarenje"},
	"Indoor Cycling":                   {"Indoor cycling", "Велотренажёр", "Sobni bicikl"},
	"Outdoor Cycling":                  {"Outdoor cycling", "Велопрогулка", "Vožnja bicikla"},
	"Swimming":                         {"Swimming", "Плавание", "Plivanje"},
	"Rowing":                           {"Rowing", "Гребля", "Veslanje"},
	"Yoga":                             {"Yoga", "Йога", "Joga"},
	"Pilates":                          {"Pilates", "Пилатес", "Pilates"},
	"Traditional Strength Training":    {"Strength training", "Силовая тренировка", "Trening snage"},
	"Functional Strength Training":     {"Functional strength training", "Функциональная тренировка", "Funkcionalni trening"},
	"High Intensity Interval Training": {"Interval training", "Интервальная тренировка", "Intervalni trening"},
	"HIIT":                             {"Interval training", "Интервальная тренировка", "Intervalni trening"},
	"Soccer":                           {"Soccer", "Футбол", "Fudbal"},
	"Basketball":                       {"Basketball", "Баскетбол", "Košarka"},
}

func (s *DB) recentWorkout(ctx context.Context, date, lang string, now time.Time) (*health.DailyInsightNarrativeFact, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	var name string
	var days, n, minutes int
	var pulse, previous *int
	sql := dbtmetrics.WorkoutContextSQL(s.productArchiveRelation(ctx, "workouts", "tenant_native_workout_v1"))
	err := s.pool.QueryRow(ctx, sql, date, now, s.reportTZLocationContext(ctx).String()).Scan(&name, &days, &n, &minutes, &pulse, &previous)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	i := map[string]int{"ru": 1, "sr": 2}[lang]
	label, known := workoutLabels[name]
	if !known {
		label = [3]string{"Workout", "Тренировка", "Trening"}
	}
	when := [3][3]string{{"Today", "Yesterday", "Two days ago"}, {"Сегодня", "Вчера", "Позавчера"}, {"Danas", "Juče", "Prekjuče"}}[i][days]
	unit := [3]string{" min", " мин", " min"}[i]
	duration := fmt.Sprint(minutes) + unit
	text := when + " · " + label[i] + " · " + duration
	values := []string{duration}
	if pulse != nil {
		hr := fmt.Sprint(*pulse) + [3]string{" bpm", " уд/мин", " otk/min"}[i]
		text += [3]string{", average heart rate ", ", средний пульс ", ", prosečan puls "}[i] + hr
		values = append(values, hr)
	}
	if known && previous != nil {
		mean := fmt.Sprint(*previous) + unit
		text += [3]string{". Average duration of the previous three sessions of this type was ", ". Три предыдущие тренировки этого типа длились в среднем ", ". Prethodna tri treninga ovog tipa trajala su u proseku "}[i] + mean
		values = append(values, mean)
	}
	return &health.DailyInsightNarrativeFact{ID: "recent_workout", Domain: "activity", Meaning: "latest_completed_workout", Window: fmt.Sprintf("days_ago=%d sessions_on_day=%d", days, n), Authority: "recorded", Fresh: true, Statement: text + ".", DisplayValues: values, EvidenceIDs: []string{"recent_workout"}}, nil
}
