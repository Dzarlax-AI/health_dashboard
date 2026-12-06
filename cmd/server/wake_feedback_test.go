package main

import (
	"testing"
	"time"
)

func TestTrySendWakeFeedbackAfterMorningWithoutDBDoesNothing(t *testing.T) {
	if trySendWakeFeedbackAfterMorning(nil, "2026-08-05", time.Now()) {
		t.Fatal("wake feedback reported published without a database")
	}
}
