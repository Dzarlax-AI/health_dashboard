package ui

import "testing"

func TestMaskAPIKeyKeepsOnlySuffix(t *testing.T) {
	got := maskAPIKey("abcdefghijklmnopqrstuvwxyz1234567890")
	if got != "...34567890" {
		t.Fatalf("maskAPIKey() = %q, want suffix-only mask", got)
	}
}

func TestMaskAPIKeyDoesNotExposeShortKeys(t *testing.T) {
	got := maskAPIKey("short")
	if got != "********" {
		t.Fatalf("maskAPIKey(short) = %q, want full mask", got)
	}
}

func TestMaskAPIKeyEightCharsBoundary(t *testing.T) {
	got := maskAPIKey("12345678")
	if got != "********" {
		t.Fatalf("maskAPIKey(8 chars) = %q, want full mask", got)
	}
}
