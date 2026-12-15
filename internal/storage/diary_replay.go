package storage

import (
	"context"
	"errors"
	"fmt"
	"health-receiver/internal/ai"
	"regexp"
	"strings"
	"time"

	"health-receiver/internal/health"
)

// A replay cannot close the original tenant's pool.
type diaryPool struct{ storagePool }

func (diaryPool) Close() {}

// NewDiaryReplay creates an isolated clock and pattern cache for one completed
// local day. Use only with an offline, tenant-scoped read-only pool. The source
// owns the borrowed pool. Stop replay workers before closing the source.
func (s *DB) NewDiaryReplay(ctx context.Context, date string) (*DB, error) {
	if !s.diaryReadOnly(ctx) {
		return nil, errors.New("diary replay requires a read-only source")
	}
	loc, err := s.reportTZLocationStrict(ctx)
	if err != nil {
		return nil, err
	}
	d, err := time.ParseInLocation(time.DateOnly, date, loc)
	if err != nil || date >= time.Now().In(loc).Format(time.DateOnly) {
		return nil, errors.New("expected a completed local date")
	}
	now := d.AddDate(0, 0, 1).Add(-time.Second)
	return &DB{pool: diaryPool{s.pool}, dailyInsightNowFn: func() time.Time { return now }}, nil
}

// BuildDiaryReplay uses retained aggregates, which may include later revisions.
func (s *DB) BuildDiaryReplay(ctx context.Context, lang string) (*health.DailyInsightSnapshot, error) {
	if _, ok := s.pool.(diaryPool); !ok || s.dailyInsightNowFn == nil || !s.diaryReadOnly(ctx) {
		return nil, errors.New("expected an offline diary replay")
	}
	now := s.dailyInsightNow()
	date := now.Format(time.DateOnly)
	return s.historicalSnapshot(ctx, date, lang, func(snap *health.DailyInsightSnapshot, b *health.BriefingResponse) {
		if snap.Date != date || b.Date != date {
			return
		}
		snap.DayPart = "evening"
		snap.EveningActivity = health.EveningActivityFact(b, lang)
		s.addPersonalWindow(ctx, snap, b, lang, now, 121)
	})
}

func (s *DB) diaryReadOnly(ctx context.Context) bool {
	var enabled bool
	return s.pool.QueryRow(ctx, "SELECT current_setting('default_transaction_read_only')::boolean AND current_setting('transaction_read_only')::boolean").Scan(&enabled) == nil && enabled
}

// Only retain ordinary Russian prose. Drop addresses, numbers, identifiers
// and possible proper names instead of passing them to the editor.
var diaryProse = regexp.MustCompile("^[А-Яа-яЁё .,!?…«»—–:;()\\-]+$")
var diaryName = regexp.MustCompile("[а-яё,] +[А-ЯЁ]|[(«:;] *[А-ЯЁ]|[А-ЯЁ]{2}|^[А-ЯЁ][а-яё]+,")

func cleanDiaryText(text string) bool {
	return text != "" && len([]rune(text)) <= 1000 && diaryProse.MatchString(text) && !diaryName.MatchString(text) && ai.RejectSensitiveMetrics([]byte(text)) == nil
}

func (s *DB) ReplayLocation() *time.Location { return s.dailyInsightNow().Location() }

// DiaryArchive returns at most one retained version per previous local day.
func (s *DB) DiaryArchive(ctx context.Context) ([]string, error) {
	if _, ok := s.pool.(diaryPool); !ok {
		return nil, errors.New("expected offline diary replay")
	}
	now := s.dailyInsightNow()
	date := now.Format(time.DateOnly)
	rows, err := s.pool.Query(ctx, `SELECT date,narrative->'insight'->>'text' FROM daily_insight_narrative_slots
 WHERE slot='overall' AND lang='ru' AND date<$1 AND date>=$2 AND updated_at<$3
 AND generation_state='ready' AND narrative_input_hash=material_input_hash
 AND narrative->'insight'->>'text' IS NOT NULL ORDER BY date DESC LIMIT 90`, date, subtractDays(date, 90), time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var d, text string
		if err := rows.Scan(&d, &text); err != nil {
			return nil, err
		}
		text = strings.TrimSpace(text)
		if !cleanDiaryText(text) {
			continue
		}
		then, e := time.Parse(time.DateOnly, d)
		if e != nil {
			continue
		}
		today, _ := time.Parse(time.DateOnly, date)
		out = append(out, fmt.Sprintf("%d дн. назад — %s", int(today.Sub(then).Hours()/24), text))
		if len(out) == 10 {
			break
		}
	}
	return out, rows.Err()
}
