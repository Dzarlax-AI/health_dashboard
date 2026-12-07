package insight

// MetricEntryID is the presentation catalog entry of a monitor tile key, for
// the catalog texts (plain, so_what) the AI phrasing input carries.
func MetricEntryID(tile string) string { return tileEntry[tile] }
