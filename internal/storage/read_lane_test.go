package storage

import (
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestReadLaneInsideTransactionRunsInlineInOrder(t *testing.T) {
	unit := &DB{pool: &cacheTransaction{}}
	if unit.concurrentReads() {
		t.Fatal("a transaction handle must not allow concurrent reads")
	}
	var order []string
	first := startReadLane(unit, func() (int, error) { order = append(order, "first"); return 1, nil })
	skipped := startReadLane(unit, func() (int, error) { order = append(order, "skipped"); return 2, nil })
	order = append(order, "main")
	if v, err := first.result(); v != 1 || err != nil {
		t.Fatalf("first lane = %d, %v", v, err)
	}
	skipped.wait() // never needed: a sequential lane is not run
	if got := strings.Join(order, ","); got != "main,first" {
		t.Fatalf("order = %s, want main,first", got)
	}
}

func TestReadLaneOnPoolRunsConcurrently(t *testing.T) {
	db := &DB{pool: (*pgxpool.Pool)(nil)}
	if !db.concurrentReads() {
		t.Fatal("a pool handle must allow concurrent reads")
	}
	var running, peak atomic.Int32
	var mu sync.Mutex
	gate := make(chan struct{})
	lanes := make([]*readLane[int], 3)
	for i := range lanes {
		lanes[i] = startReadLane(db, func() (int, error) {
			n := running.Add(1)
			mu.Lock()
			if n > peak.Load() {
				peak.Store(n)
			}
			mu.Unlock()
			<-gate
			running.Add(-1)
			return i, nil
		})
	}
	deadline := time.Now().Add(5 * time.Second)
	for running.Load() < int32(len(lanes)) && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	close(gate)
	for i, lane := range lanes {
		if v, err := lane.result(); v != i || err != nil {
			t.Fatalf("lane %d = %d, %v", i, v, err)
		}
	}
	if peak.Load() != int32(len(lanes)) {
		t.Fatalf("peak concurrent lanes = %d, want %d", peak.Load(), len(lanes))
	}
}

func TestReadLaneReturnsErrorAndRepanicsInCaller(t *testing.T) {
	db := &DB{pool: (*pgxpool.Pool)(nil)}
	want := errors.New("read failed")
	failed := startReadLane(db, func() (int, error) { return 0, want })
	if _, err := failed.result(); !errors.Is(err, want) {
		t.Fatalf("error = %v, want %v", err, want)
	}
	panicking := startReadLane(db, func() (int, error) { panic("lane panic") })
	panicking.wait()
	defer func() {
		if p := recover(); p != "lane panic" {
			t.Fatalf("recovered %v, want the lane's panic", p)
		}
	}()
	_, _ = panicking.result()
	t.Fatal("result did not re-panic")
}
