package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"health-receiver/internal/handler"
	"health-receiver/internal/health"
)

func TestShutdownIngestHonorsDeadlineWhenReplayIsBlocked(t *testing.T) {
	ingest := handler.New(nil, nil, health.HRZones{})
	release := make(chan struct{})
	defer close(release)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- shutdownIngest(ctx, ingest, func() {}, func() { <-release })
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err=%v, want deadline exceeded", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("shutdown blocked on the replay past its deadline")
	}
}

func TestShutdownIngestProceedsWhenReplayFinishes(t *testing.T) {
	ingest := handler.New(nil, nil, health.HRZones{})
	if err := shutdownIngest(context.Background(), ingest, func() {}, func() {}); err != nil {
		t.Fatal(err)
	}
}
