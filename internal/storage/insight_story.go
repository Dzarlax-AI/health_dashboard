package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
)

// PrepareInsightStory adds writer-only context after material hashing. Historical
// cards are editorial hints and cannot be cited to justify a new claim.
func (s *DB) PrepareInsightStory(ctx context.Context, in *health.AIInsightInput) error {
	return s.prepareInsightStory(ctx, in, nil)
}

type acceptedStory struct {
	day    string
	title  string
	topics []string
	sport  string
}

func (s *DB) prepareInsightStory(ctx context.Context, in *health.AIInsightInput, prior []acceptedStory) error {
	if in.Slot != "overall" || in.Locale != "ru" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 750*time.Millisecond)
	defer cancel()
	loc := s.reportTZLocationContext(ctx)
	start, err := time.ParseInLocation(time.DateOnly, in.Date, loc)
	if err != nil {
		return err
	}
	since := subtractDays(in.Date, 90)
	rows, err := s.pool.Query(ctx, `select $1::text::date-date::date, narrative->'insight'->'fact_ids',narrative->'insight'->>'text',coalesce(narrative->>'story_sport','')
 from daily_insight_narrative_slots where lang=$2 and slot='overall' and date >= $3 and date<$1 and updated_at<$4
 and generation_state='ready' and narrative_input_hash=material_input_hash
 and narrative->'insight'->>'text' is not null order by date desc limit 90`, in.Date, in.Locale, since, start)
	if err != nil {
		return err
	}
	defer rows.Close()
	history := []map[string]any{}
	var titles []string
	today, _ := time.Parse(time.DateOnly, in.Date)
	for i := len(prior) - 1; i >= 0; i-- {
		card := prior[i]
		day, e := time.Parse(time.DateOnly, card.day)
		if e != nil || card.day >= in.Date || card.day < since {
			continue
		}
		age := int(today.Sub(day).Hours() / 24)
		history = append(history, map[string]any{"age": age, "topics": card.topics, "sport": card.sport})
		if card.title != "" && len(titles) < 10 {
			titles = append(titles, fmt.Sprintf("%d дн. назад — %s", age, card.title))
		}
	}
	for rows.Next() {
		var age int
		var raw []byte
		var prose, sport string
		var ids []string
		if err = rows.Scan(&age, &raw, &prose, &sport); err != nil {
			return err
		}
		if json.Unmarshal(raw, &ids) != nil {
			continue
		}
		history = append(history, map[string]any{"age": age, "topics": ids, "sport": sport})
		if title := insightTitle(prose); title != "" && len(titles) < 10 {
			titles = append(titles, fmt.Sprintf("%d дн. назад — %s", age, title))
		}
	}
	if err = rows.Err(); err != nil {
		return err
	}
	var memory []string
	var effective string
	var hours float64
	err = s.pool.QueryRow(ctx, `select effective_date,goal_hours from `+s.productArchiveRelation(ctx, "sleep_goal", "tenant_native_sleep_goal_v1")+`
 where effective_date<=$1 and updated_at<$2 order by effective_date desc limit 1`, in.Date, start).Scan(&effective, &hours)
	if err == nil && effective >= since {
		memory = append(memory, fmt.Sprintf("Цель сна с %s — %g ч", effective, hours))
	} else if err != nil && err != pgx.ErrNoRows {
		return err
	}
	sports, err := s.pool.Query(ctx, `select name,count(distinct (start_time at time zone $3)::date) as days
 from `+s.productArchiveRelation(ctx, "workouts", "tenant_native_workout_v1")+`
 where start_time>=$1 and end_time<$2 and end_time>start_time and duration_sec>0
 group by name having count(distinct date_trunc('week',start_time at time zone $3))>=3 order by days desc,name limit 5`, start.AddDate(0, 0, -90), start, loc.String())
	if err != nil {
		return err
	}
	defer sports.Close()
	for sports.Next() {
		var sport string
		var days int
		if err = sports.Scan(&sport, &days); err != nil {
			return err
		}
		if label, ok := workoutLabels[sport]; ok {
			memory = append(memory, fmt.Sprintf("%s · за предыдущие 90 дней записано тренировочных дней — %d", label[1], days))
		}
	}
	if err = sports.Err(); err != nil {
		return err
	}
	facts := map[string]any{}
	var partial, changes []string
	for _, f := range in.Facts {
		if f.Fresh && f.Statement != "" {
			facts[f.ID] = map[string]any{"domain": f.Domain, "sport": f.StorySport, "gap": f.StoryGap, "pattern": f.HasPersonalPattern, "today": strings.HasPrefix(f.Statement, "Сегодня · ")}
		}
	}
	for _, d := range in.DomainStates {
		if d.DataState == "partial" || d.Confidence == "low" {
			partial = append(partial, d.Domain)
		}
	}
	if p := in.PreviousCard; p != nil && p.Date == in.Date {
		changes = p.Updated
		history = append(history, map[string]any{"age": 0, "topics": p.Mentioned})
		if p.Headline != "" {
			titles = append([]string{p.Headline}, titles...)
		}
	}
	raw, err := json.Marshal(map[string]any{"part": in.DayPart, "facts": facts, "partial": partial, "history": history, "changes": changes})
	if err != nil {
		return err
	}
	story := &health.InsightStory{Memory: memory}
	err = s.pool.QueryRow(ctx, dbtmetrics.InsightStorySQL, string(raw)).Scan(&story.Theme, &story.IDs, &story.Basis)
	if err != nil && err != pgx.ErrNoRows {
		return err
	}
	in.Story = story
	in.PreviousHeadlines = titles
	return nil
}

func citedSport(in health.AIInsightInput, ids []string) string {
	for _, id := range ids {
		if id != "recent_workout" {
			continue
		}
		for _, f := range in.Facts {
			if f.ID == id && f.Fresh {
				if _, known := workoutLabels[f.StorySport]; known {
					return f.StorySport
				}
			}
		}
	}
	return ""
}
