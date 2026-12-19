package dbtmetrics

import (
	_ "embed"
	"regexp"
	"strings"
	"unicode"
)

//go:embed macros/device_kind_v1.sql
var deviceKindMacro string

// DeviceKindSQL classifies a HealthKit source as 'ring' | 'watch' | 'phone' |
// 'other': the kind the app reported (metric_sources), else by display name.
// It is the single device-kind rule; every source-priority decision derives
// from it. The columns of metric_sources are named so that an unqualified
// source expression always means the caller's column.
func DeviceKindSQL(source string) string {
	return strings.ReplaceAll(macroBody(deviceKindMacro), "{{ source }}", source)
}

var deviceKindCall = regexp.MustCompile(`\{\{ device_kind_v1\('([^']*)'\) \}\}`)

// expandDeviceKind resolves nested device_kind_v1('<sql expression>') calls.
func expandDeviceKind(body string) string {
	if !strings.Contains(body, "{{ device_kind_v1(") {
		return body
	}
	return deviceKindCall.ReplaceAllStringFunc(body, func(call string) string {
		return DeviceKindSQL(deviceKindCall.FindStringSubmatch(call)[1])
	})
}

var deviceKindSpaces = strings.NewReplacer(" ", " ", " ", " ", " ", " ", " ", " ", " ", " ")

// DeviceKind mirrors the display-name part of DeviceKindSQL: lower-cased, unicode spaces
// normalized; ring first (ringconn|oura|ultrahuman|word "ring"), then
// watch|ultra, then iphone.
func DeviceKind(name string) string {
	s := deviceKindSpaces.Replace(strings.ToLower(name))
	switch {
	case strings.Contains(s, "ringconn") || strings.Contains(s, "oura") || strings.Contains(s, "ultrahuman") || hasWord(s, "ring"):
		return "ring"
	case strings.Contains(s, "watch") || strings.Contains(s, "ultra"):
		return "watch"
	case strings.Contains(s, "iphone"):
		return "phone"
	}
	return "other"
}

// ringPrograms name ring companion apps inside a bundle identifier. No real
// ring upload has been seen yet, so this is not an exact list: a bundle it
// misses falls back to the display name, which knows the same brands.
var ringPrograms = []string{"ringconn", "ouraring", "ultrahuman"}

// ReportedDeviceKind classifies a source by the HealthKit fields the app
// sends; "" means they do not decide and the display name does. The product
// type counts only for Apple's own bundle: a third-party app may report the
// model of the iPhone it ran on.
func ReportedDeviceKind(bundle, productType string) string {
	b := strings.ToLower(bundle)
	for _, program := range ringPrograms {
		if strings.Contains(b, program) {
			return "ring"
		}
	}
	if b != "com.apple.health" && !strings.HasPrefix(b, "com.apple.health.") {
		return ""
	}
	switch {
	case strings.HasPrefix(productType, "Watch"):
		return "watch"
	case strings.HasPrefix(productType, "iPhone"):
		return "phone"
	}
	return ""
}

// hasWord reports whether word occurs bounded by non-word characters, like
// PostgreSQL's \m...\M (letters, digits and underscore are word characters).
func hasWord(s, word string) bool {
	isWord := func(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) }
	for from := 0; ; {
		i := strings.Index(s[from:], word)
		if i < 0 {
			return false
		}
		start, end := from+i, from+i+len(word)
		before, after := true, true
		if start > 0 {
			r := []rune(s[:start])
			before = !isWord(r[len(r)-1])
		}
		if end < len(s) {
			for _, r := range s[end:] {
				after = !isWord(r)
				break
			}
		}
		if before && after {
			return true
		}
		from = start + 1
	}
}
