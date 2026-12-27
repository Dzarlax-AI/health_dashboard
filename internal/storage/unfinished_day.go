package storage

import "strings"

// UnfinishedDay is the profile's current date when a day of the metric is a total
// that still grows until midnight (steps, energy, distance), "" otherwise. Such a
// day is left out of minimums, averages and period comparisons. Sleep is summed
// too, but a night is not a total of the running day.
func (s *DB) UnfinishedDay(metric string) string {
	if !UsesCurrentMetricSum(metric) || strings.HasPrefix(CanonicalMetricName(metric), "sleep_") {
		return ""
	}
	return s.Today()
}

// SplitUnfinishedDay parts the day points into the finished days and the value of
// the unfinished one, nil when it is not among them.
func SplitUnfinishedDay(points []DataPoint, day string) (finished []DataPoint, unfinished *DataPoint) {
	if day == "" {
		return points, nil
	}
	for _, p := range points {
		if strings.HasPrefix(p.Date, day) {
			point := p
			unfinished = &point
		} else {
			finished = append(finished, p)
		}
	}
	return finished, unfinished
}
