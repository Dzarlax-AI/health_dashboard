package dbtmetrics

import (
	_ "embed"
	"strings"
)

//go:embed models/hrv_receipt_points_v1.sql
var hrvReceiptPointsModel string

//go:embed models/semantic_hrv_observation_v1.sql
var semanticHRVObservationModel string

const (
	hrvReceiptMetricPointsRef = `{{ source('source_data','metric_points') }}`
	hrvReceiptHealthRecords   = `{{ source('source_data','health_records') }}`
	hrvObservationInputRef    = `{{ ref('hrv_receipt_points_v1') if var('hrv_receipt_inputs', false) or var('tenant_native_catalog', false) else source('source_data','hrv_point') }}`
)

// modelBody drops the (possibly multi-line) config() call that opens a dbt model file.
func modelBody(model string) string {
	model = strings.TrimSpace(model)
	if !strings.HasPrefix(model, "{{ config(") {
		panic("embedded dbt model has no config call")
	}
	end := strings.Index(model, ") }}")
	if end < 0 {
		panic("embedded dbt model has an unterminated config call")
	}
	return strings.TrimSpace(model[end+len(") }}"):])
}

// ReadinessHRVObservationSQL renders semantic_hrv_observation_v1 (on hrv_receipt_points_v1) over the
// tenant tables for the Go reader: the same HRV eligibility rules as the dbt model, with the HRV
// points limited to the date texts between fromParam and toParam (inclusive, 'YYYY-MM-DD', SQL
// expressions). It is a select statement; wrap it in parentheses to use it as a relation.
func ReadinessHRVObservationSQL(fromParam, toParam string) string {
	receipt := modelBody(hrvReceiptPointsModel)
	receipt = strings.Replace(receipt, hrvReceiptMetricPointsRef,
		"(select * from metric_points where metric_name='heart_rate_variability' and substring(date,1,10) between "+
			fromParam+" and "+toParam+")", 1)
	receipt = strings.Replace(receipt, hrvReceiptHealthRecords, "health_records", 1)
	observation := modelBody(semanticHRVObservationModel)
	observation = strings.Replace(observation, hrvObservationInputRef, "("+receipt+")", 1)
	if strings.Contains(observation, "{{") || strings.Contains(observation, "{%") {
		panic("unresolved template text in the HRV observation model")
	}
	return observation
}

// ReadinessNightVitalsLiveSQL is readiness_night_vitals_v1 over the live tenant tables for the wake dates
// fromParam..toParam (SQL expressions of 'YYYY-MM-DD' text). Points are read from pointFrom..pointTo
// (the wake range widened by the night window reach). Wake dates are computed in one pass.
func ReadinessNightVitalsLiveSQL(wakeFrom, wakeTo, pointFrom, pointTo string) string {
	nights := "(select * from completed_night_sleep where wake_date between " + wakeFrom + " and " + wakeTo + ")"
	episodes := "(select * from completed_sleep_episode where wake_date between " + wakeFrom + " and " + wakeTo + ")"
	points := "(select * from metric_points where metric_name in ('heart_rate','sleep_deep','sleep_rem','sleep_core','sleep_unspecified','sleep_awake') and substring(date,1,10) between " +
		pointFrom + " and " + pointTo + ")"
	hrv := "(" + ReadinessHRVObservationSQL(pointFrom, pointTo) + ")"
	return ReadinessNightVitalsSQL(nights, episodes, points, hrv, "source_epochs")
}
