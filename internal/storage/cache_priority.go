package storage

import (
	"context"
	"sync"
)

// CachePriorityLock serializes cache mutations while allowing foreground work
// to acquire the lock before queued background work. It does not preempt a
// background operation that already holds the lock.
//
// The zero value is ready to use. Lock and Unlock preserve the sync.Mutex-like
// API used by existing foreground callers; background callers use
// LockBackground so shutdown can cancel a queued acquisition.
type CachePriorityLock struct {
	mu                sync.Mutex
	held              bool
	waitingForeground int
	waitingBackground int
	changed           chan struct{}

	// Group background mode. While groupHolders > 0 the lock is held by that
	// many holders of one group (held is false). The group key must be
	// comparable; callers use a pointer, one per run.
	group        any
	groupHolders int
	// waitingByGroup counts queued LockBackgroundGroup callers per group; the
	// rest of waitingBackground are waiters of no group (LockBackground).
	waitingByGroup map[any]int
}

func (l *CachePriorityLock) changedLocked() <-chan struct{} {
	if l.changed == nil {
		l.changed = make(chan struct{})
	}
	return l.changed
}

func (l *CachePriorityLock) signalLocked() {
	if l.changed != nil {
		close(l.changed)
	}
	l.changed = make(chan struct{})
}

// Lock acquires the lock as foreground work. Foreground waiters are counted
// before blocking, so a newly arriving background waiter cannot pass them.
func (l *CachePriorityLock) Lock() {
	l.mu.Lock()
	l.waitingForeground++
	l.signalLocked()
	for {
		if !l.held && l.groupHolders == 0 {
			l.held = true
			l.waitingForeground--
			l.signalLocked()
			l.mu.Unlock()
			return
		}
		changed := l.changedLocked()
		l.mu.Unlock()
		<-changed
		l.mu.Lock()
	}
}

// LockBackground acquires the lock only when no foreground waiter is queued.
// Cancellation removes the waiter without changing lock ownership.
func (l *CachePriorityLock) LockBackground(ctx context.Context) error {
	if ctx == nil {
		return context.Canceled
	}
	registered := false
	for {
		l.mu.Lock()
		if err := ctx.Err(); err != nil {
			if registered {
				l.waitingBackground--
				l.signalLocked()
			}
			l.mu.Unlock()
			return err
		}
		if !l.held && l.groupHolders == 0 && l.waitingForeground == 0 {
			l.held = true
			if registered {
				l.waitingBackground--
			}
			l.signalLocked()
			l.mu.Unlock()
			return nil
		}
		if !registered {
			registered = true
			l.waitingBackground++
			l.signalLocked()
		}
		changed := l.changedLocked()
		l.mu.Unlock()
		select {
		case <-ctx.Done():
			l.mu.Lock()
			if registered {
				l.waitingBackground--
				l.signalLocked()
				registered = false
			}
			l.mu.Unlock()
			return ctx.Err()
		case <-changed:
		}
	}
}

// LockBackgroundGroup acquires the lock as background work of group. Any
// number of callers of the same group may hold it at once; foreground callers
// and background callers of another group (or of none) are excluded while any
// holder remains, exactly as for LockBackground. A queued foreground waiter
// blocks every new acquisition, joining an already-held group included, so
// the holders drain and foreground runs next. Likewise a queued background
// waiter of another group (or of none) stops further joins, so a group whose
// members keep re-acquiring cannot starve it. group must be comparable and
// non-nil (a per-run pointer). Release each holding with Unlock.
// Cancellation removes the waiter without changing lock ownership.
func (l *CachePriorityLock) LockBackgroundGroup(ctx context.Context, group any) error {
	if ctx == nil {
		return context.Canceled
	}
	if group == nil {
		panic("storage: LockBackgroundGroup with a nil group")
	}
	registered := false
	unregisterLocked := func() {
		l.waitingBackground--
		l.waitingByGroup[group]--
		if l.waitingByGroup[group] == 0 {
			delete(l.waitingByGroup, group)
		}
		registered = false
		l.signalLocked()
	}
	for {
		l.mu.Lock()
		if err := ctx.Err(); err != nil {
			if registered {
				unregisterLocked()
			}
			l.mu.Unlock()
			return err
		}
		if l.canJoinGroupLocked(group, registered) {
			l.group = group
			l.groupHolders++
			if registered {
				unregisterLocked()
			}
			l.signalLocked()
			l.mu.Unlock()
			return nil
		}
		if !registered {
			registered = true
			l.waitingBackground++
			if l.waitingByGroup == nil {
				l.waitingByGroup = map[any]int{}
			}
			l.waitingByGroup[group]++
			l.signalLocked()
		}
		changed := l.changedLocked()
		l.mu.Unlock()
		select {
		case <-ctx.Done():
			l.mu.Lock()
			if registered {
				unregisterLocked()
			}
			l.mu.Unlock()
			return ctx.Err()
		case <-changed:
		}
	}
}

// canJoinGroupLocked reports whether a LockBackgroundGroup caller of group may
// acquire now. registered says the caller is counted in waitingBackground.
func (l *CachePriorityLock) canJoinGroupLocked(group any, registered bool) bool {
	if l.held || l.waitingForeground > 0 {
		return false
	}
	if l.groupHolders == 0 {
		return true
	}
	if l.group != group {
		return false
	}
	// Joining a held group: yield to waiters outside the group.
	others := l.waitingBackground - l.waitingByGroup[group]
	return others == 0
}

// Unlock releases one holding (the exclusive one, or one member of the held
// group) and wakes all waiters to re-check foreground priority.
func (l *CachePriorityLock) Unlock() {
	l.mu.Lock()
	defer l.mu.Unlock()
	switch {
	case l.held:
		l.held = false
	case l.groupHolders > 0:
		l.groupHolders--
		if l.groupHolders == 0 {
			l.group = nil
		}
	default:
		panic("storage: unlock of unlocked CachePriorityLock")
	}
	l.signalLocked()
}
