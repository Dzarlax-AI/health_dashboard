package storage

import (
	"context"
	"testing"
	"time"
)

// seedSignatureChannels writes HRV, wrist temperature and respiratory rate
// samples at 05:00 on `date` and on 15 baseline days. Fresh baselines occupy
// days 1..15 before date; stale ones days 15..29 (newest baseline sample is
// 15 days old). Today equals the baseline, so no metric signal fires and only
// a stored illness_signature flag can carry evidence.
func seedSignatureChannels(t *testing.T, db *DB, date string, stale bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var recordID int64
	if err := db.pool.QueryRow(ctx, `INSERT INTO health_records (payload) VALUES ('{}') RETURNING id`).Scan(&recordID); err != nil {
		t.Fatal(err)
	}
	first, last := 1, 15
	if stale {
		first, last = 15, 29
	}
	_, err := db.pool.Exec(ctx, `INSERT INTO metric_points(health_record_id,metric_name,date,source,qty,quality)
		SELECT $1, m.metric, ($2::date - i)::text || ' 05:00:00 +0000', 'A', m.qty, 'ok'
		FROM (VALUES ('heart_rate_variability',50),('wrist_temperature',35),('respiratory_rate',15)) m(metric,qty)
		CROSS JOIN (SELECT generate_series($3::int,$4::int) AS i UNION ALL SELECT 0) days`, recordID, date, first, last)
	if err != nil {
		t.Fatal(err)
	}
}
