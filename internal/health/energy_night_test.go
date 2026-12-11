package health

import (
	"math"
	"testing"
	"time"
)

func energyNightFixture(hrvToday float64, quality string, hrToday float64) (hrv, hr []NightObservation) {
	for i := 0; i <= 29; i++ {
		d := isoAddDays("2026-12-10", -i)
		v, h := 50.0+float64(i%5), 55.0+float64(i%3)
		if i == 0 {
			v, h = hrvToday, hrToday
		}
		o := NightObservation{Date: d, Channel: NightChannelHRV, Value: v, N: 5, Source: "w", Epoch: "e", Method: "sdnn", Quality: "final"}
		if i == 0 {
			o.Quality = quality
		}
		hrv = append(hrv, o)
		hr = append(hr, NightObservation{Date: d, Channel: NightChannelHR, Value: h, N: 20, Source: "w", Epoch: "e", Method: "min"})
	}
	return
}

func isoAddDays(d string, n int) string {
	t, _ := time.Parse("2006-01-02", d)
	return t.AddDate(0, 0, n).Format("2006-01-02")
}

func TestEnergyNightVitalsMatchesZToday(t *testing.T) {
	hrv, hr := energyNightFixture(42, "final", 60)
	v := BuildEnergyNightVitals(&hrv[0], BuildNightBaseline(NightChannelHRV, "2026-12-10", hrv), &hr[0], BuildNightBaseline(NightChannelHR, "2026-12-10", hr))
	wantH := BuildNightBaseline(NightChannelHRV, "2026-12-10", hrv).ZToday(NightEstimatorMeanSD)
	wantR := BuildNightBaseline(NightChannelHR, "2026-12-10", hr).ZToday(NightEstimatorMeanSD)
	if v.HRVZ == nil || *v.HRVZ != *wantH || v.RHRZ == nil || *v.RHRZ != *wantR || v.HRVCapped || v.RHRBase == nil {
		t.Fatalf("%+v want hrv %v rhr %v", v, wantH, wantR)
	}
	if *v.HRVZ > -1 || math.IsNaN(*v.HRVZ) {
		t.Fatalf("fixture should give a strong negative HRV z: %v", *v.HRVZ)
	}
}

func TestEnergyNightVitalsAbsentIsNil(t *testing.T) {
	hrv, hr := energyNightFixture(42, "final", 60)
	// no night of the date: nothing, not 0
	v := BuildEnergyNightVitals(nil, BuildNightBaseline(NightChannelHRV, "2026-12-10", hrv[1:]), nil, BuildNightBaseline(NightChannelHR, "2026-12-10", hr[1:]))
	if v.HRVZ != nil || v.RHRZ != nil || v.RHRBase != nil {
		t.Fatalf("no night: %+v", v)
	}
	// warming baseline: fewer than 7 baseline nights
	v = BuildEnergyNightVitals(&hrv[0], BuildNightBaseline(NightChannelHRV, "2026-12-10", hrv[:12]), &hr[0], BuildNightBaseline(NightChannelHR, "2026-12-10", hr[:12]))
	if v.HRVZ != nil || v.RHRZ != nil || v.RHRBase != nil {
		t.Fatalf("warming baseline: %+v", v)
	}
}

// S4-8: an HRV night of 3 samples cannot reach the strongest 'rest' outcome alone.
func TestEnergyNightVitalsLimitedHRVIsCapped(t *testing.T) {
	hrv, hr := energyNightFixture(42, "limited", 55) // heart rate at its usual level: no agreement
	v := BuildEnergyNightVitals(&hrv[0], BuildNightBaseline(NightChannelHRV, "2026-12-10", hrv), &hr[0], BuildNightBaseline(NightChannelHR, "2026-12-10", hr))
	if v.HRVZ == nil || *v.HRVZ != EnergyLimitedHRVZCap || !v.HRVCapped || *v.HRVZ <= -1 || *v.HRVZ > -0.5 {
		t.Fatalf("limited HRV must be capped above -1 and still <= -0.5: %+v", v)
	}
	// a raised heart rate agrees: no cap
	hrv, hr = energyNightFixture(42, "limited", 70)
	v = BuildEnergyNightVitals(&hrv[0], BuildNightBaseline(NightChannelHRV, "2026-12-10", hrv), &hr[0], BuildNightBaseline(NightChannelHR, "2026-12-10", hr))
	if v.HRVCapped || v.HRVZ == nil || *v.HRVZ > -1 || v.RHRZ == nil || *v.RHRZ < EnergyRHRAgreeZ {
		t.Fatalf("agreeing heart rate must lift the cap: %+v", v)
	}
	// a final night is never capped
	hrv, hr = energyNightFixture(42, "final", 55)
	v = BuildEnergyNightVitals(&hrv[0], BuildNightBaseline(NightChannelHRV, "2026-12-10", hrv), &hr[0], BuildNightBaseline(NightChannelHR, "2026-12-10", hr))
	if v.HRVCapped {
		t.Fatalf("final night capped: %+v", v)
	}
}
