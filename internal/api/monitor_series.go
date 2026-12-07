package api

// MonitorSeriesPoint is one day of a monitor tile's series.
type MonitorSeriesPoint struct {
	// Date is the wake date for night vitals, the calendar day otherwise.
	Date  string  `json:"date"`
	Value float64 `json:"value"`
}

// MonitorSeriesResponse is the history of one Today monitor tile, read from the
// same sources as the monitor itself (breathing and SpO2 over the main-sleep
// window by wake date). Days without a value are absent, never zero.
type MonitorSeriesResponse struct {
	Key    string               `json:"key"`
	From   string               `json:"from"`
	To     string               `json:"to"`
	Points []MonitorSeriesPoint `json:"points"`
}
