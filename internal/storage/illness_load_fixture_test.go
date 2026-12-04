package storage

import (
	"context"
	"testing"
	"time"
)

// seedAwakeHRForLoad writes synthetic heart-rate points: one baseline sample
// day per entry of baselineDays (a steady 60 bpm, three points in one hour)
// and, per entry of loadDays, a fully covered awake window (08:00-15:59, 12
// five-minute points per hour) at hr bpm. With the HR-awake SD floor of 3 bpm
// and hr=69 against a 60 bpm baseline each load day has hourly z=3, i.e. a
// reference-scale load of 8*(3-0.5)=20 z-hours.
func seedAwakeHRForLoad(t *testing.T, db *DB, baselineDays, loadDays []string, hr float64, hours int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var recordID int64
	if err := db.pool.QueryRow(ctx, `INSERT INTO health_records (payload) VALUES ('{}') RETURNING id`).Scan(&recordID); err != nil {
		t.Fatal(err)
	}
	for _, d := range baselineDays {
		for m := 0; m < 3; m++ {
			_, err := db.pool.Exec(ctx, `INSERT INTO metric_points(health_record_id,metric_name,date,source,qty,quality)
				VALUES ($1,'heart_rate',$2||' 09:'||lpad(($3*5)::text,2,'0')||':00 +0000','A',60,'ok')`, recordID, d, m)
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, d := range loadDays {
		_, err := db.pool.Exec(ctx, `INSERT INTO metric_points(health_record_id,metric_name,date,source,qty,quality)
			SELECT $1,'heart_rate',to_char($2::date + h*interval '1 hour' + m*interval '5 minutes','YYYY-MM-DD HH24:MI:SS')||' +0000','A',$3,'ok'
			FROM generate_series(8,7+$4::int) h CROSS JOIN generate_series(0,11) m`, recordID, d, hr, hours)
		if err != nil {
			t.Fatal(err)
		}
	}
}

func daysRange(from string, n int) []string {
	start, _ := time.Parse(isoDate, from)
	out := make([]string, n)
	for i := range out {
		out[i] = start.AddDate(0, 0, i).Format(isoDate)
	}
	return out
}
