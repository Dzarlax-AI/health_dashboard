package storage

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"

	"health-receiver/internal/ai"
)

const labSetting = "_insight_lab_v1"

var labProviders = []string{"openai", "gemini", "anthropic"}
var labSlots = []string{"default", "overall", "sleep", "recovery", "energy", "workout"}
var labEvents = []string{"morning", "sleep", "recovery", "energy", "activity", "stress", "workout", "pattern", "evening"}
var modelID = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,119}$")

type LabRole struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Effort   string `json:"effort"`
}
type LabPair struct {
	Author   LabRole `json:"author"`
	Reviewer LabRole `json:"reviewer"`
}
type LabRoute struct {
	Slot string  `json:"slot"`
	Pair LabPair `json:"pair"`
}
type LabRule struct {
	Event     string `json:"event"`
	Enabled   bool   `json:"enabled"`
	Overall   bool   `json:"overall"`
	Minutes   int    `json:"minutes"`
	Threshold int    `json:"threshold"`
	Days      int    `json:"days"`
}
type InsightLabConfig struct {
	Enabled bool       `json:"enabled"`
	Routes  []LabRoute `json:"routes"`
	Rules   []LabRule  `json:"rules"`
}

func defaultInsightLab() InsightLabConfig {
	var c InsightLabConfig
	luna := LabRole{"openai", "gpt-6-luna", "medium"}
	for _, slot := range labSlots {
		r := LabRoute{Slot: slot}
		if slot == "default" {
			r.Pair = LabPair{luna, luna}
		}
		c.Routes = append(c.Routes, r)
	}
	for _, e := range labEvents {
		rule := LabRule{Event: e, Enabled: true, Overall: true, Days: 7}
		switch e {
		case "energy":
			rule.Minutes = 30
			rule.Threshold = 5
		case "activity":
			rule.Minutes = 30
			rule.Threshold = 1000
		case "stress", "pattern":
			rule.Minutes = 60
		}
		c.Rules = append(c.Rules, rule)
	}
	return c
}
func (c InsightLabConfig) rule(event string) LabRule {
	for _, r := range c.Rules {
		if r.Event == event {
			return r
		}
	}
	return LabRule{}
}
func (c InsightLabConfig) pair(slot string) LabPair {
	var base, p LabPair
	for _, r := range c.Routes {
		if r.Slot == "default" {
			base = r.Pair
		}
		if r.Slot == slot {
			p = r.Pair
		}
	}
	if p.Author == (LabRole{}) {
		p.Author = base.Author
	}
	if p.Reviewer == (LabRole{}) {
		p.Reviewer = base.Reviewer
	}
	return p
}
func (r LabRole) valid() bool {
	p, err := ai.LabProvider(r.Provider)
	if err != nil || !modelID.MatchString(r.Model) {
		return false
	}
	if r.Provider == "gemini" {
		return strings.HasPrefix(r.Model, "gemini-") && ai.ValidGeminiThinkingLevel(r.Model, r.Effort)
	}
	if r.Provider == "anthropic" {
		return strings.HasPrefix(r.Model, "claude-") && ai.ValidReasoningEffortForProvider(p.Descriptor(), r.Effort)
	}
	return ai.ValidReasoningEffortForProviderModel(r.Provider, r.Model, r.Effort)
}
func (c InsightLabConfig) valid() bool {
	if len(c.Routes) != len(labSlots) || len(c.Rules) != len(labEvents) {
		return false
	}
	for i, s := range labSlots {
		p := c.pair(s)
		if c.Routes[i].Slot != s || !p.Author.valid() || !p.Reviewer.valid() {
			return false
		}
	}
	for i, e := range labEvents {
		r := c.Rules[i]
		if r.Event != e || r.Days < 1 || r.Days > 7 || r.Minutes < 0 || r.Minutes > 1440 || r.Threshold < 0 || r.Threshold > 100000 {
			return false
		}
	}
	return true
}
func labKey(id string) string { return "_insight_lab_" + id + "_api_key" }
func (s *DB) labSettings(ctx context.Context, cfg AIConfig) (InsightLabConfig, map[string]string, error) {
	c := defaultInsightLab()
	raw, err := s.GetSettingStrictContext(ctx, labSetting)
	if err != nil {
		return c, nil, err
	}
	if raw != "" {
		c = InsightLabConfig{}
		if json.Unmarshal([]byte(raw), &c) != nil || !c.valid() {
			return c, nil, errors.New("invalid insight configuration")
		}
	}
	keys := map[string]string{}
	for _, id := range labProviders {
		key, err := s.GetSettingStrictContext(ctx, labKey(id))
		if err != nil {
			return c, nil, err
		}
		// Preserve legacy key inheritance without activating Claude lab routes on service setup.
		if key == "" && id != ai.ProviderAnthropic {
			key = cfg.SettingsFor(id).APIKey
		}
		keys[id] = key
	}
	return c, keys, nil
}
func (s *DB) loadLab(cfg *AIConfig) {
	a := s.journalAccess.Load()
	if a == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if !a.verify(ctx) {
		cfg.lab = &InsightLabConfig{Enabled: true}
		return
	}
	c, k, err := s.labSettings(ctx, *cfg)
	if err != nil {
		cfg.lab = &InsightLabConfig{Enabled: true}
		return
	}
	if c.Enabled {
		cfg.lab = &c
		cfg.labKeys = k
	}
}
func (cfg AIConfig) ForInsight(slot, lang string) AIConfig {
	if cfg.lab == nil || lang != "ru" {
		return cfg
	}
	cfg.labSlot = slot
	return cfg
}
func (cfg AIConfig) labActive() bool { return cfg.lab != nil && cfg.labSlot != "" }
func (cfg AIConfig) labResolve(review bool) (ai.Provider, ai.ProviderConfig, error) {
	pair := cfg.lab.pair(cfg.labSlot)
	role := pair.Author
	if review {
		role = pair.Reviewer
	}
	c := ai.ProviderConfig{Model: role.Model, ReasoningEffort: role.Effort, APIKey: cfg.labKeys[role.Provider], MaxOutputTokens: ai.TodayWriterMaxTokens}
	if cfg.MaxOutputTokens > 0 {
		c.MaxOutputTokens = min(cfg.MaxOutputTokens, c.MaxOutputTokens)
	}
	if review {
		c.MaxOutputTokens = ai.TodayReviewMaxTokens
	}
	if !role.valid() || c.APIKey == "" {
		return nil, ai.ProviderConfig{}, errors.New("lab route unavailable")
	}
	p, e := ai.LabProvider(role.Provider)
	return p, c, e
}
func (cfg AIConfig) letterAuthor(c ai.ProviderConfig) ai.ProviderConfig {
	if cfg.labActive() {
		return c
	}
	return letterConfig(c)
}
