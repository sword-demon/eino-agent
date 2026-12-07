package conversation

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestKeyedLockerSerializesSameKey(t *testing.T) {
	locker := newKeyedLocker()
	var active, maxActive int32
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			release, err := locker.acquire(context.Background(), "session")
			if err != nil {
				t.Errorf("acquire: %v", err)
				return
			}
			current := atomic.AddInt32(&active, 1)
			for {
				previous := atomic.LoadInt32(&maxActive)
				if current <= previous || atomic.CompareAndSwapInt32(&maxActive, previous, current) {
					break
				}
			}
			time.Sleep(time.Millisecond)
			atomic.AddInt32(&active, -1)
			release()
		}()
	}
	wg.Wait()
	if got := atomic.LoadInt32(&maxActive); got != 1 {
		t.Fatalf("max concurrent holders = %d, want 1", got)
	}
	if len(locker.locks) != 0 {
		t.Fatalf("lock map retained %d entries", len(locker.locks))
	}
}

func TestKeyedLockerAllowsDifferentKeys(t *testing.T) {
	locker := newKeyedLocker()
	releaseA, err := locker.acquire(context.Background(), "a")
	if err != nil {
		t.Fatalf("acquire a: %v", err)
	}
	defer releaseA()

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	releaseB, err := locker.acquire(ctx, "b")
	if err != nil {
		t.Fatalf("acquire b while a held: %v", err)
	}
	releaseB()
}

func TestKeyedLockerHonorsContextWhileWaiting(t *testing.T) {
	locker := newKeyedLocker()
	release, err := locker.acquire(context.Background(), "session")
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer release()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := locker.acquire(ctx, "session"); !errors.Is(err, context.Canceled) {
		t.Fatalf("waiting acquire error = %v, want context.Canceled", err)
	}
}
