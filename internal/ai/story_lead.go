package ai

import (
	"slices"
	"strings"

	"health-receiver/internal/health"
)

// Keep the writer's free choice separate from the evidence used for review.
// Convert the common comparison phrases to observations without suggesting a lead.
func freeStoryInput(input health.AIInsightInput) health.AIInsightInput {
	if reviewTask(input) != "overall" {
		return input
	}
	input.Facts = slices.Clone(input.Facts)
	for i := range input.Facts {
		f := &input.Facts[i]
		switch f.ID {
		case "today_load":
			if part, ok := strings.CutPrefix(f.Statement, "Highest recorded active energy among completed hours during "); ok {
				f.Statement = "active_energy_peak_period=" + part + "; scope=recorded_completed_hours"
			}
		case "today_energy_change":
			if f.Statement == "Current energy score below morning but more than half the morning level remains" {
				f.Statement = "current_vs_morning=lower; remaining_fraction_of_morning>0.5"
			}
		}
	}
	return input
}
