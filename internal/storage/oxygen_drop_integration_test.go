package storage

import (
	"context"
	"testing"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
)

func TestOxygenDropRule(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	run := func(values string) (held, single int) {
		t.Helper()
		if err := db.pool.QueryRow(context.Background(), `with oxygen_samples(source,qty,at) as (
			select s, q::real, ('2026-05-20 '||a)::timestamptz from (values `+values+`) v(s,q,a)
		) select count(*) filter (where level='held'), count(*) filter (where level='single') from (`+dbtmetrics.OxygenDropSQL+`) d`).Scan(&held, &single); err != nil {
			t.Fatal(err)
		}
		return
	}
	for name, c := range map[string]struct {
		values       string
		held, single int
	}{
		"two in a row":           {`('w',91,'03:00Z'),('w',91,'03:30Z')`, 1, 0},
		"too far apart":          {`('w',91,'03:00Z'),('w',91,'04:31Z')`, 0, 0},
		"a normal one between":   {`('w',91,'03:00Z'),('w',95,'03:15Z'),('w',91,'03:30Z')`, 0, 0},
		"two devices":            {`('w',91,'03:00Z'),('r',91,'03:10Z')`, 0, 0},
		"one very low":           {`('w',89,'03:00Z')`, 0, 1},
		"limits are not reached": {`('w',92,'03:00Z'),('w',92,'03:30Z'),('r',90,'03:00Z')`, 0, 0},
		"one reading, two rows":  {`('w',91,'03:00Z'),('w',91,'04:00+01')`, 0, 0},
	} {
		if held, single := run(c.values); held != c.held || single != c.single {
			t.Errorf("%s: held=%d single=%d", name, held, single)
		}
	}
}
