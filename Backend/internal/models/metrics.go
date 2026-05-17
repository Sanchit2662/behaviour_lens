package models

// SystemMetrics is a point-in-time snapshot of backend health and activity.
// Served by GET /api/stats and consumed by the dashboard stats bar.
type SystemMetrics struct {
	TotalEvents      int64   `json:"total_events"`
	ActiveUsers      int     `json:"active_users"`
	PatternsDetected int64   `json:"patterns_detected"`
	AbandonmentRate  float64 `json:"abandonment_rate"`
	AsOf             int64   `json:"as_of"`
}

// TrendBucket is one hour-sized bucket of pattern counts.
// Served by GET /api/patterns/trends and consumed by the dashboard trend chart.
type TrendBucket struct {
	Hour           string `json:"hour"`            // start of hour, RFC3339 UTC
	Hesitation     int    `json:"hesitation"`
	NavigationLoop int    `json:"navigation_loop"`
	Abandonment    int    `json:"abandonment"`
	Total          int    `json:"total"`
}
