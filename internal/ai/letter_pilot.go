//go:build insightpilot

package ai

import "health-receiver/internal/health"

// DiaryObservationCount measures the writer's selection without exporting its contents.
func DiaryObservationCount(in health.AIInsightInput) int {
	_, b := letterContext(in)
	return len(b.Observations)
}
