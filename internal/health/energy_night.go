package health

// Energy night inputs (science audit, stage 4, unit 4.C). The HRV z and the resting-heart-rate z of the
// Energy verdict come from the shared night series: the value is the night of the wake date D, the baseline
// is the nights D-29..D-7 of the same cohort (at least 7 nights, spread floors), the estimator is mean/SD
// (Energy's family; S4-3), and only z_today is used (no 0.6/0.4 blend). A missing night or a stale or warming
// baseline gives no z at all (nil), never 0 and never a daily-mean fallback (S4-6).

const (
	// EnergyHRVLimitedQuality is the NightObservation.Quality of an HRV night built from 3 samples.
	EnergyHRVLimitedQuality = "limited"
	// EnergyRHRAgreeZ is the resting-heart-rate z at which a raised heart rate "agrees" with a low HRV
	// (the mirror of the HRV verdict gate z <= -1).
	EnergyRHRAgreeZ = 1.0
	// EnergyLimitedHRVZCap is the lowest HRV z a "limited" night (n = 3) can pass to the verdict when no
	// raised heart rate agrees: above -1, so it cannot reach 'rest' alone, below -0.5, so it still counts
	// toward 'active_recovery' (S4-8).
	EnergyLimitedHRVZCap = -0.75
)

// EnergyNightVitals are the night-series inputs of the Energy verdict for one date. A nil pointer means the
// component is absent.
type EnergyNightVitals struct {
	HRVZ    *float64 // HRV z_today (mean/SD), after the limited-quality cap
	RHRZ    *float64 // heart-rate z_today (mean/SD)
	RHRBase *float64 // baseline mean of the night heart rate, bpm
	// HRVCapped is true when HRVZ was raised to EnergyLimitedHRVZCap (S4-8).
	HRVCapped bool
}

// BuildEnergyNightVitals derives the Energy inputs from the HRV and heart-rate observations of the date and
// their baselines. hrvObs and hrObs may be nil (no night).
func BuildEnergyNightVitals(hrvObs *NightObservation, hrvBase NightBaseline, hrObs *NightObservation, hrBase NightBaseline) EnergyNightVitals {
	var v EnergyNightVitals
	if hrObs != nil && hrBase.Usability() == "" {
		v.RHRZ = hrBase.ZToday(NightEstimatorMeanSD)
		m := hrBase.Mean
		v.RHRBase = &m
	}
	if hrvObs != nil && hrvBase.Usability() == "" {
		v.HRVZ = hrvBase.ZToday(NightEstimatorMeanSD)
	}
	if v.HRVZ != nil && hrvObs.Quality == EnergyHRVLimitedQuality && *v.HRVZ < EnergyLimitedHRVZCap &&
		(v.RHRZ == nil || *v.RHRZ < EnergyRHRAgreeZ) {
		c := EnergyLimitedHRVZCap
		v.HRVZ, v.HRVCapped = &c, true
	}
	return v
}
