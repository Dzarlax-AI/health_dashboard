package api

import (
	"errors"
	"slices"
	"strings"
)

// ScreenBlockComparison is the catalog v10 period comparison block.
const ScreenBlockComparison = "comparison"

// Comparison row statuses. better and worse are relative to the metric's
// favourable direction; up and down are used when the metric has none.
const (
	ScreenComparisonBetter       = "better"
	ScreenComparisonWorse        = "worse"
	ScreenComparisonUp           = "up"
	ScreenComparisonDown         = "down"
	ScreenComparisonStable       = "stable"
	ScreenComparisonInsufficient = "insufficient"
)

// ScreenComparisonStatuses lists every row status.
var ScreenComparisonStatuses = []string{ScreenComparisonBetter, ScreenComparisonWorse, ScreenComparisonUp, ScreenComparisonDown, ScreenComparisonStable, ScreenComparisonInsufficient}

// ScreenComparison compares the last completed period [From, To] with the
// previous equal period [PreviousFrom, PreviousTo]. Today is never part of
// either period. Rows keep the server order.
type ScreenComparison struct {
	From         string `json:"from"`
	To           string `json:"to"`
	PreviousFrom string `json:"previous_from"`
	PreviousTo   string `json:"previous_to"`
	// PeriodText is the localized label of both periods.
	PeriodText string `json:"period_text"`
	Note       string `json:"note,omitempty"`
	// ValueLabel, BaselineLabel and ChangeLabel name the three columns
	// ("Now", "Before", "Change") in the screen language.
	ValueLabel    string                `json:"value_label,omitempty"`
	BaselineLabel string                `json:"baseline_label,omitempty"`
	ChangeLabel   string                `json:"change_label,omitempty"`
	Rows          []ScreenComparisonRow `json:"rows"`
}

// ScreenComparisonRow is one metric of a comparison. ValueText and
// BaselineText are the period means; they are empty when that period has no
// value. ChangeText is empty for insufficient rows. Tone and Trend follow the
// open-string rules of the catalog.
type ScreenComparisonRow struct {
	ID           string `json:"id"`
	Label        string `json:"label"`
	ValueText    string `json:"value_text,omitempty"`
	BaselineText string `json:"baseline_text,omitempty"`
	ChangeText   string `json:"change_text,omitempty"`
	// Status is better, worse, up, down, stable or insufficient.
	Status     string `json:"status"`
	StatusText string `json:"status_text"`
	Tone       string `json:"tone,omitempty"`
	Trend      string `json:"trend,omitempty"`
	// Days is the period length; DaysWithData and PreviousDaysWithData count
	// the days with a value in each period.
	Days                 int               `json:"days"`
	DaysWithData         int               `json:"days_with_data"`
	PreviousDaysWithData int               `json:"previous_days_with_data"`
	CoverageText         string            `json:"coverage_text"`
	Navigation           *ScreenNavigation `json:"navigation,omitempty"`
}

func (c *ScreenComparison) validate() error {
	if !isDate(c.From) || !isDate(c.To) || !isDate(c.PreviousFrom) || !isDate(c.PreviousTo) ||
		c.From > c.To || c.PreviousFrom > c.PreviousTo || c.PreviousTo >= c.From || strings.TrimSpace(c.PeriodText) == "" || len(c.Rows) == 0 {
		return errors.New("comparison needs ordered periods, period_text and rows")
	}
	seen := map[string]bool{}
	for _, r := range c.Rows {
		if r.ID == "" || seen[r.ID] || strings.TrimSpace(r.Label) == "" || strings.TrimSpace(r.StatusText) == "" || strings.TrimSpace(r.CoverageText) == "" ||
			!slices.Contains(ScreenComparisonStatuses, r.Status) || r.Days < 1 ||
			r.DaysWithData < 0 || r.DaysWithData > r.Days || r.PreviousDaysWithData < 0 || r.PreviousDaysWithData > r.Days {
			return errors.New("invalid comparison row")
		}
		if r.Status != ScreenComparisonInsufficient && (r.ValueText == "" || r.BaselineText == "" || r.ChangeText == "") {
			return errors.New("a compared row needs value, baseline and change")
		}
		if r.Navigation != nil {
			if err := r.Navigation.validate(); err != nil {
				return err
			}
		}
		seen[r.ID] = true
	}
	return nil
}
