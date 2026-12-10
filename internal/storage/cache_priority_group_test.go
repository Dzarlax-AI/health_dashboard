package storage

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

type lockState struct {
	held                  bool
	holders               int
	foreground, bgWaiting int
}

func waitForLock(t *testing.T, l *CachePriorityLock, pred func(lockState) bool) {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		l.mu.Lock()
		st := lockState{l.held, l.groupHolders, l.waitingForeground, l.waitingBackground}
		if pred(st) {
			l.mu.Unlock()
			return
		}
		changed := l.changedLocked()
		l.mu.Unlock()
		select {
		case <-changed:
		case <-deadline:
			t.Fatalf("timed out waiting for lock state (last %+v)", st)
		}
	}
}

func expectBlocked(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
		t.Fatalf("%s acquired too early", what)
	case <-time.After(40 * time.Millisecond):
	}
}

func expectAcquired(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatalf("%s did not acquire", what)
	}
}

func goLock(f func() error) <-chan struct{} {
	ch := make(chan struct{})
	go func() {
		if f() == nil {
			close(ch)
		}
	}()
	return ch
}

func TestCachePriorityLockGroupMembersShare(t *testing.T) {
	var l CachePriorityLock
	g := new(int)
	for i := 0; i < 3; i++ {
		if err := l.LockBackgroundGroup(context.Background(), g); err != nil {
			t.Fatal(err)
		}
	}
	waitForLock(t, &l, func(s lockState) bool { return !s.held && s.holders == 3 })
	l.Unlock()
	l.Unlock()
	waitForLock(t, &l, func(s lockState) bool { return s.holders == 1 })
	l.Unlock()
	waitForLock(t, &l, func(s lockState) bool { return s.holders == 0 && !s.held })
	// Fully released: exclusive acquisition works again.
	l.Lock()
	l.Unlock()
}

func TestCachePriorityLockGroupExcludesOthers(t *testing.T) {
	var l CachePriorityLock
	g1, g2 := new(int), new(int)
	if err := l.LockBackgroundGroup(context.Background(), g1); err != nil {
		t.Fatal(err)
	}
	fg := goLock(func() error { l.Lock(); return nil })
	waitForLock(t, &l, func(s lockState) bool { return s.foreground == 1 })
	other := goLock(func() error { return l.LockBackgroundGroup(context.Background(), g2) })
	plain := goLock(func() error { return l.LockBackground(context.Background()) })
	waitForLock(t, &l, func(s lockState) bool { return s.bgWaiting == 2 })
	expectBlocked(t, fg, "foreground")
	expectBlocked(t, other, "other group")
	expectBlocked(t, plain, "ungrouped background")
	l.Unlock() // last g1 holder: foreground wins next
	expectAcquired(t, fg, "foreground")
	expectBlocked(t, other, "other group behind foreground")
	l.Unlock()
	// One of the two background waiters gets it; exclusion between them holds.
	select {
	case <-other:
		expectBlocked(t, plain, "ungrouped background while other group holds")
		l.Unlock()
		expectAcquired(t, plain, "ungrouped background")
		l.Unlock()
	case <-plain:
		expectBlocked(t, other, "other group while plain holds")
		l.Unlock()
		expectAcquired(t, other, "other group")
		l.Unlock()
	case <-time.After(2 * time.Second):
		t.Fatal("no background waiter acquired after foreground")
	}
}

func TestCachePriorityLockExclusiveHolderBlocksGroupMember(t *testing.T) {
	var l CachePriorityLock
	l.Lock() // exclusive holder first
	g := new(int)
	member := goLock(func() error { return l.LockBackgroundGroup(context.Background(), g) })
	waitForLock(t, &l, func(s lockState) bool { return s.bgWaiting == 1 })
	expectBlocked(t, member, "group member while exclusive held")
	l.Unlock()
	expectAcquired(t, member, "group member")
	l.Unlock()
}

func TestCachePriorityLockForegroundQueuedBlocksNewGroupMembers(t *testing.T) {
	var l CachePriorityLock
	g := new(int)
	if err := l.LockBackgroundGroup(context.Background(), g); err != nil {
		t.Fatal(err)
	}
	fg := goLock(func() error { l.Lock(); return nil })
	waitForLock(t, &l, func(s lockState) bool { return s.foreground == 1 })
	joiner := goLock(func() error { return l.LockBackgroundGroup(context.Background(), g) })
	waitForLock(t, &l, func(s lockState) bool { return s.bgWaiting == 1 })
	expectBlocked(t, joiner, "group joiner while foreground queued")
	l.Unlock()
	expectAcquired(t, fg, "foreground")
	expectBlocked(t, joiner, "group joiner while foreground holds")
	l.Unlock()
	expectAcquired(t, joiner, "group joiner after foreground")
	l.Unlock()
}

func TestCachePriorityLockOtherBackgroundWaiterStopsGroupJoins(t *testing.T) {
	var l CachePriorityLock
	g := new(int)
	if err := l.LockBackgroundGroup(context.Background(), g); err != nil {
		t.Fatal(err)
	}
	plain := goLock(func() error { return l.LockBackground(context.Background()) })
	waitForLock(t, &l, func(s lockState) bool { return s.bgWaiting == 1 })
	joiner := goLock(func() error { return l.LockBackgroundGroup(context.Background(), g) })
	waitForLock(t, &l, func(s lockState) bool { return s.bgWaiting == 2 })
	expectBlocked(t, joiner, "joiner behind a waiting outsider")
	l.Unlock()
	// Once the group drains, either waiter may win; the other waits for it.
	first, second := plain, joiner
	select {
	case <-joiner:
		first, second = joiner, plain
	case <-plain:
	case <-time.After(2 * time.Second):
		t.Fatal("nobody acquired after the group drained")
	}
	_ = first
	expectBlocked(t, second, "second waiter while the first holds")
	l.Unlock()
	expectAcquired(t, second, "second waiter")
	l.Unlock()
}

func TestCachePriorityLockGroupCancellation(t *testing.T) {
	var l CachePriorityLock
	l.Lock()
	ctx, cancel := context.WithCancel(context.Background())
	res := make(chan error, 1)
	g := new(int)
	go func() { res <- l.LockBackgroundGroup(ctx, g) }()
	waitForLock(t, &l, func(s lockState) bool { return s.bgWaiting == 1 })
	cancel()
	if err := <-res; !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	waitForLock(t, &l, func(s lockState) bool { return s.bgWaiting == 0 && s.held })
	l.mu.Lock()
	if len(l.waitingByGroup) != 0 {
		t.Fatalf("group waiter leaked: %v", l.waitingByGroup)
	}
	l.mu.Unlock()
	l.Unlock()
	// An already-cancelled context never acquires and leaves nothing behind.
	if err := l.LockBackgroundGroup(ctx, g); !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-cancelled err = %v", err)
	}
	waitForLock(t, &l, func(s lockState) bool { return s.holders == 0 && !s.held && s.bgWaiting == 0 })
}

// A cancelled waiter that blocked a group's joiners must not leave them stuck.
func TestCachePriorityLockCancelledOutsiderReleasesGroupJoins(t *testing.T) {
	var l CachePriorityLock
	g := new(int)
	if err := l.LockBackgroundGroup(context.Background(), g); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	res := make(chan error, 1)
	go func() { res <- l.LockBackground(ctx) }()
	waitForLock(t, &l, func(s lockState) bool { return s.bgWaiting == 1 })
	joiner := goLock(func() error { return l.LockBackgroundGroup(context.Background(), g) })
	waitForLock(t, &l, func(s lockState) bool { return s.bgWaiting == 2 })
	expectBlocked(t, joiner, "joiner")
	cancel()
	<-res
	expectAcquired(t, joiner, "joiner after outsider cancelled")
	l.Unlock()
	l.Unlock()
}

func TestCachePriorityLockExistingBehaviourUnchanged(t *testing.T) {
	var l CachePriorityLock
	if err := l.LockBackground(context.Background()); err != nil {
		t.Fatal(err)
	}
	// LockBackground is exclusive with itself.
	second := goLock(func() error { return l.LockBackground(context.Background()) })
	expectBlocked(t, second, "second plain background")
	l.Unlock()
	expectAcquired(t, second, "second plain background")
	l.Unlock()
	defer func() {
		if recover() == nil {
			t.Fatal("unlock of unlocked lock must panic")
		}
	}()
	l.Unlock()
}

// Foreground work keeps getting through while group members churn.
func TestCachePriorityLockForegroundNotStarvedByGroupChurn(t *testing.T) {
	var l CachePriorityLock
	g := new(int)
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for ctx.Err() == nil {
				if l.LockBackgroundGroup(ctx, g) != nil {
					return
				}
				time.Sleep(time.Millisecond)
				l.Unlock()
			}
		}()
	}
	for i := 0; i < 20; i++ {
		done := make(chan struct{})
		go func() { l.Lock(); l.Unlock(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("foreground starved by group churn")
		}
	}
	cancel()
	wg.Wait()
}

// Under churn, group members never overlap with an exclusive holder.
func TestCachePriorityLockGroupMutualExclusionUnderChurn(t *testing.T) {
	var l CachePriorityLock
	g := new(int)
	var mu sync.Mutex
	members, exclusive, violations := 0, 0, 0
	var wg sync.WaitGroup
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				if l.LockBackgroundGroup(context.Background(), g) != nil {
					return
				}
				mu.Lock()
				members++
				if exclusive > 0 {
					violations++
				}
				mu.Unlock()
				time.Sleep(100 * time.Microsecond)
				mu.Lock()
				members--
				mu.Unlock()
				l.Unlock()
			}
		}()
	}
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(fg bool) {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				if fg {
					l.Lock()
				} else if l.LockBackground(context.Background()) != nil {
					return
				}
				mu.Lock()
				exclusive++
				if exclusive > 1 || members > 0 {
					violations++
				}
				mu.Unlock()
				time.Sleep(100 * time.Microsecond)
				mu.Lock()
				exclusive--
				mu.Unlock()
				l.Unlock()
			}
		}(i == 0)
	}
	wg.Wait()
	if violations != 0 {
		t.Fatalf("%d exclusion violations", violations)
	}
}
