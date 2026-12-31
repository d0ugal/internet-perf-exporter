package collectors

import "context"

// TestCoordinator ensures only one internet performance test runs at a time
// across all backends to prevent network bandwidth contention
type TestCoordinator struct {
	slot chan struct{}
}

var globalCoordinator = &TestCoordinator{slot: make(chan struct{}, 1)}

// GetCoordinator returns the global test coordinator
func GetCoordinator() *TestCoordinator {
	return globalCoordinator
}

// Lock waits for any running test to finish. It returns false if ctx is
// cancelled first.
func (tc *TestCoordinator) Lock(ctx context.Context) bool {
	select {
	case tc.slot <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

// TryLock attempts to acquire the lock for running a test.
// Returns true if the lock was acquired, false if another test is currently running.
func (tc *TestCoordinator) TryLock() bool {
	select {
	case tc.slot <- struct{}{}:
		return true
	default:
		return false
	}
}

// Unlock releases the lock after a test completes.
func (tc *TestCoordinator) Unlock() {
	<-tc.slot
}
