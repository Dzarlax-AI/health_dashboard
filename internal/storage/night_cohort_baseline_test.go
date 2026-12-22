package storage

import (
	"math"
	"testing"

	"health-receiver/internal/health"
)

// The watch led until yesterday, the ring leads today: yesterday's value of the ring is
// judged by the ring's nights, never by the norm of the watch.
func TestCohortBaselineIsOfTheSeriesDevice(t *testing.T) {
	const today = "2026-03-10"
	yesterday := subtractDays(today, 1)
	night := func(source string, value float64) readinessNightChannel {
		return readinessNightChannel{Source: source, Epoch: "e1", Method: "m", Value: value, N: 30}
	}
	n := &NightSeries{nights: map[string]*readinessNightRow{}}
	for i := 0; i < 40; i++ {
		d := subtractDays(today, i)
		watch, ring := night("Apple Watch", 60+float64(i%3)), night("RingConn", 50+float64(i%3))
		r := &readinessNightRow{Date: d}
		if d == today {
			r.HR = &ring
			r.Others = []readinessNightOther{{Channel: health.NightChannelHR, readinessNightChannel: watch}}
		} else {
			r.HR = &watch
			r.Others = []readinessNightOther{{Channel: health.NightChannelHR, readinessNightChannel: ring}}
		}
		n.nights[d] = r
	}
	anchor := n.Observation(today, health.NightChannelHR)
	if anchor == nil || anchor.Source != "RingConn" {
		t.Fatalf("anchor %+v", anchor)
	}
	picked, own := n.Baseline(yesterday, health.NightChannelHR), n.CohortBaseline(yesterday, health.NightChannelHR, anchor)
	if math.Abs(picked.Mean-61) > 1 {
		t.Fatalf("the picked device's baseline is the watch's, got %v", picked.Mean)
	}
	if own.Usability() != "" || math.Abs(own.Mean-51) > 1 {
		t.Fatalf("yesterday's ring value meets %v (%s), want the ring's own 51", own.Mean, own.Usability())
	}
	if same := n.CohortBaseline(today, health.NightChannelHR, anchor); same.Mean != n.Baseline(today, health.NightChannelHR).Mean {
		t.Fatalf("the picked device's day changed: %v", same.Mean)
	}
	if none := n.CohortBaseline(yesterday, health.NightChannelHR, nil); none.Mean != picked.Mean {
		t.Fatalf("without an anchor the baseline changed: %v", none.Mean)
	}
}
