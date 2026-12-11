package storage

import (
	"log"
	"runtime/debug"
	"sync"
	"sync/atomic"
)

// readLane runs one read-only part of a request next to the caller when the
// handle is a connection pool, and inline at the point where its result is
// first needed when the handle is a transaction (a pgx transaction is one
// connection and must not be used by two goroutines; its reads also keep their
// original order). A lane only reads; it never writes through the handle
// except where the read path itself already journals decisions, which are
// independent idempotent statements. Because a concurrent lane starts before
// the caller's earlier steps have succeeded, a request that later fails may
// still have journaled the lane's receipts; each receipt records a decision
// exactly as its inputs produced it, as the sequential request would have had
// it reached that stage.
//
// A panic in a concurrent lane is re-raised in the caller's goroutine when the
// result is taken, so it reaches the same recovery as before.
type readLane[T any] struct {
	once     sync.Once
	done     chan struct{}
	run      func() (T, error)
	val      T
	err      error
	panicked any
	stack    []byte
	async    bool
	taken    atomic.Bool
}

// concurrentReads reports whether reads of this handle may run on several
// pool connections at once: true for a pool, false inside a transaction.
func (s *DB) concurrentReads() bool {
	if s == nil || s.pool == nil {
		return false
	}
	_, inTx := s.pool.(*cacheTransaction)
	return !inTx
}

func startReadLane[T any](s *DB, run func() (T, error)) *readLane[T] {
	l := &readLane[T]{done: make(chan struct{}), run: run, async: s.concurrentReads()}
	if l.async {
		go l.exec()
	}
	return l
}

func (l *readLane[T]) exec() {
	l.once.Do(func() {
		defer close(l.done)
		defer func() {
			if p := recover(); p != nil {
				l.panicked, l.stack = p, debug.Stack()
			}
		}()
		l.val, l.err = l.run()
	})
}

// result waits for a concurrent lane, or runs a sequential lane now.
func (l *readLane[T]) result() (T, error) {
	if !l.async {
		l.exec()
	}
	<-l.done
	l.taken.Store(true)
	if l.panicked != nil {
		panic(l.panicked)
	}
	return l.val, l.err
}

// wait blocks until a started concurrent lane has finished, so no lane
// outlives the request that started it. A sequential lane that was never
// needed is not run. When the caller returned early (an earlier error) and
// never took the result, a panic of the lane is logged rather than raised:
// the sequential code would not have reached that stage, so the caller's own
// error stays the outcome.
func (l *readLane[T]) wait() {
	if !l.async {
		return
	}
	<-l.done
	if l.panicked != nil && !l.taken.Load() {
		log.Printf("[READ_LANE] panic in an unused read lane: %v\n%s", l.panicked, l.stack)
	}
}
