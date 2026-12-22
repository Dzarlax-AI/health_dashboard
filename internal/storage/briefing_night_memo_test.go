package storage

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"health-receiver/internal/health"
)

type nightFixtureTx struct {
	pgx.Tx
	query func(context.Context, string, ...any) (pgx.Rows, error)
}

func (tx *nightFixtureTx) Query(ctx context.Context, statement string, args ...any) (pgx.Rows, error) {
	return tx.query(ctx, statement, args...)
}

type nightFixturePool struct {
	storagePool
	today string
}

func (pool nightFixturePool) Query(_ context.Context, query string, args ...any) (pgx.Rows, error) {
	first, last := args[0].(string), args[1].(string)
	from, to := []string{first}, []string{last}
	switch query {
	case briefingNightsSQL:
		if first != subtractDays(pool.today, 60) || last != pool.today ||
			args[2] != subtractDays(first, 3) || args[3] != addDaysText(last, 2) {
			return nil, fmt.Errorf("unexpected shared bounds %v", args[:4])
		}
		from, to = args[4].([]string), args[5].([]string)
	case readinessNightsSQL:
	default:
		return nil, fmt.Errorf("unexpected night query")
	}
	cursor := &nightFixtureRows{}
	for i := range from {
		for _, age := range []int{0, 60, 1, 29, 34, 8, 35} {
			date := subtractDays(pool.today, age)
			if date < from[i] || date > to[i] {
				continue
			}
			hr, hrv := float64(55+age), float64(48+age)
			if date == from[i] {
				hr += 3
			}
			count, hit := int64(42), int64(6)
			coverage, watch, epoch, method := 0.8, "watch", "epoch", "median"
			row := []any{date, "", &hr, &count, &hit, &watch, &epoch, &method, &date,
				&hrv, &count, &hit, &watch, &epoch, &method, &date, "final", 7.0, &coverage, &coverage, false}
			if query == briefingNightsSQL {
				row = append([]any{from[i], to[i]}, row...)
			}
			cursor.rows = append(cursor.rows, row)
		}
	}
	return cursor, nil
}

// The fixture has no stored device nights, so the nights are computed live.
type nightFixtureRow struct{}

func (nightFixtureRow) Scan(dest ...any) error { *dest[0].(*bool) = false; return nil }

func (nightFixturePool) QueryRow(context.Context, string, ...any) pgx.Row { return nightFixtureRow{} }
func (*nightFixtureTx) QueryRow(context.Context, string, ...any) pgx.Row  { return nightFixtureRow{} }

type nightFixtureRows struct {
	pgx.Rows
	rows [][]any
}

func (rows *nightFixtureRows) Next() bool { return len(rows.rows) > 0 }
func (*nightFixtureRows) Close()          {}
func (*nightFixtureRows) Err() error      { return nil }
func (rows *nightFixtureRows) Scan(dest ...any) error {
	values := rows.rows[0]
	rows.rows = rows.rows[1:]
	if len(dest) != len(values) {
		return fmt.Errorf("fixture has %d columns, scanner expects %d", len(values), len(dest))
	}
	for i, value := range values {
		reflect.ValueOf(dest[i]).Elem().Set(reflect.ValueOf(value))
	}
	return nil
}

func TestBriefingNightMemoQueryCount(t *testing.T) {
	const date = "2026-12-11"
	for _, mode := range []string{"pool", "transaction"} {
		t.Run(mode, func(t *testing.T) {
			counter := &briefingNightQueryCounter{storagePool: nightFixturePool{today: date}}
			db := &DB{pool: counter}
			if mode == "transaction" {
				db.pool = &cacheTransaction{Tx: &nightFixtureTx{query: counter.Query}, ctx: t.Context()}
			}
			for request := int32(1); request <= 2; request++ {
				ctx := withBriefingNightMemo(t.Context())
				bindBriefingNightMemo(ctx, db, date)
				var reads []*readLane[map[string]*readinessNightRow]
				ranges := [][2]string{
					{subtractDays(date, illnessNightSeriesLookbackDays), date},
					{subtractDays(date, readinessNightWindowDays-1), date},
					{subtractDays(date, 60), subtractDays(date, 1)},
					{subtractDays(date, 60), date},
				}
				for _, bounds := range ranges {
					reads = append(reads, startReadLane(db, func() (map[string]*readinessNightRow, error) {
						return db.readinessNights(ctx, bounds[0], bounds[1])
					}))
				}
				if mode == "transaction" && counter.shared.Load() != request-1 {
					t.Fatal("a transaction lane started before its result was requested")
				}
				for i, read := range reads {
					result, err := read.result()
					if err != nil {
						t.Fatal(err)
					}
					for _, age := range []int{0, 1, 8, 29, 34, 35, 60} {
						day := subtractDays(date, age)
						row, ok := result[day]
						if ok != (day >= ranges[i][0] && day <= ranges[i][1]) {
							t.Fatalf("date %s returned=%t for %v", day, ok, ranges[i])
						}
						if day == ranges[i][0] && row.HR.Value != float64(58+age) {
							t.Fatalf("incorrect boundary row for %v", ranges[i])
						}
					}
				}
				if counter.shared.Load() != request || counter.direct.Load() != 0 {
					t.Fatalf("after request %d: shared=%d direct=%d", request, counter.shared.Load(), counter.direct.Load())
				}
			}
		})
	}
}

func TestBriefingNightMemoRenderedJSON(t *testing.T) {
	const date = "2026-12-11"
	db := &DB{pool: nightFixturePool{today: date}}
	render := func(ctx context.Context) []byte {
		t.Helper()
		raw := health.RawMetrics{LastDate: date}
		if err := db.attachNightVitals(ctx, &raw); err != nil {
			t.Fatal(err)
		}
		response := health.RenderBriefing(raw, "en", nil, nil, nil, nil, nil, nil)
		if response.LatestNightHR == nil || response.LatestNightHRV == nil || len(raw.NightHR) != 4 ||
			raw.NightHR[0].Date != date || raw.NightHR[3].Date != subtractDays(date, 29) {
			t.Fatal("daily window must render both channels and its four nights newest first")
		}
		body, err := json.Marshal(response)
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	want := render(t.Context())
	ctx := withBriefingNightMemo(t.Context())
	bindBriefingNightMemo(ctx, db, date)
	if got := render(ctx); !bytes.Equal(got, want) {
		t.Fatalf("memoized rendered briefing differs:\n%s\n%s", got, want)
	}
}

func TestBriefingNightMemoRespectsSnapshotAndOlderSearch(t *testing.T) {
	const date = "2026-12-11"
	owner := &briefingNightQueryCounter{storagePool: nightFixturePool{today: date}}
	tx := &DB{pool: &cacheTransaction{Tx: &nightFixtureTx{query: owner.Query}, ctx: t.Context()}}
	other := &briefingNightQueryCounter{storagePool: nightFixturePool{today: date}}
	pool := &DB{pool: other}
	ctx := withBriefingNightMemo(t.Context())
	bindBriefingNightMemo(ctx, tx, date)
	from := subtractDays(date, 29)
	if _, err := tx.readinessNights(ctx, from, date); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.readinessNights(ctx, from, date); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.readinessNights(ctx, subtractDays(date, 90), subtractDays(date, 31)); err != nil {
		t.Fatal(err)
	}
	if owner.shared.Load() != 1 || owner.direct.Load() != 1 || other.direct.Load() != 1 || other.shared.Load() != 0 {
		t.Fatalf("owner shared/direct=%d/%d, other shared/direct=%d/%d",
			owner.shared.Load(), owner.direct.Load(), other.shared.Load(), other.direct.Load())
	}
}
