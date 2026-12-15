package ai

import (
	"context"
	"fmt"
	"health-receiver/internal/health"
	"strings"
	"testing"
)

func TestFreeStory(t *testing.T) {
	in := testAIInsightInput(t)
	in.Slot = "overall"
	in.Locale = "ru"
	in.DayPart = "evening"
	in.Facts = []health.DailyInsightNarrativeFact{{ID: "today_load", Fresh: true, Statement: "Highest recorded active energy among completed hours during afternoon"}, {ID: "today_energy_change", Fresh: true, Statement: "Current energy score below morning but more than half the morning level remains"}}
	p := &dailyInsightTestProvider{responses: []string{fmt.Sprintf(`{"version":%q,"locale":"ru","slot":"overall","insight":null}`, health.AIInsightVersion)}}
	if _, err := GenerateAIInsightSlot(context.Background(), p, ProviderConfig{}, in); err != nil {
		t.Fatal(err)
	}
	q := p.requests[0]
	for _, ban := range []string{"as the lead", "Default to no numbers", "evening recap", "with an emoji", "short headline"} {
		if strings.Contains(q.Prompt, ban) {
			t.Fatal(ban)
		}
	}
	if strings.Contains(q.Prompt, "Примеры интонации") || !strings.Contains(q.Prompt, "Что мне сейчас стоит знать") || !strings.Contains(q.Prompt, "history_") || !strings.Contains(string(q.UserPayload), in.Facts[0].Statement) || !strings.Contains(string(q.UserPayload), in.Facts[1].Statement) || !strings.Contains(in.Facts[1].Statement, "more than half") {
		t.Fatal("writer scope")
	}
}
