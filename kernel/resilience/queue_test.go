package resilience

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestConcurrencyQueueSaturatedLaneSkip(t *testing.T) {
	q := NewConcurrencyQueue(QueueConfig{
		MaxConcurrentPerCred: 1,
		MaxQueueSize:         10,
		QueueTimeout:         time.Second,
	})

	key1, rel1, err := q.AcquireAny(context.Background(), []string{"cred-a", "cred-b"})
	if err != nil || key1 != "cred-a" {
		t.Fatalf("expected cred-a, got %q err=%v", key1, err)
	}
	defer rel1()

	// cred-a is saturated; second request must immediately skip to cred-b without queuing.
	key2, rel2, err := q.AcquireAny(context.Background(), []string{"cred-a", "cred-b"})
	if err != nil || key2 != "cred-b" {
		t.Fatalf("expected saturated lane skip to cred-b, got %q err=%v", key2, err)
	}
	defer rel2()

	st := q.Stats()
	if st.ActiveTotal != 2 || st.TotalQueued != 0 {
		t.Fatalf("unexpected stats: %+v", st)
	}
}

func TestConcurrencyQueueStrictFIFOAndZeroSlotLeakOnCancel(t *testing.T) {
	q := NewConcurrencyQueue(QueueConfig{
		MaxConcurrentPerCred: 1,
		MaxQueueSize:         2,
		QueueTimeout:         2 * time.Second,
	})

	_, rel0, err := q.AcquireAny(context.Background(), []string{"cred-a"})
	if err != nil {
		t.Fatalf("initial acquire failed: %v", err)
	}

	// Enqueue waiter 1 (canceled before release) and waiter 2 (should get slot on release)
	ctx1, cancel1 := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	var err1, err2 error
	var key2 string
	var rel2 func()

	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _, err1 = q.AcquireAny(ctx1, []string{"cred-a"})
	}()

	// Wait until waiter 1 is queued
	deadline := time.Now().Add(time.Second)
	for q.Stats().Waiting < 1 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		key2, rel2, err2 = q.AcquireAny(context.Background(), []string{"cred-a"})
	}()

	for q.Stats().Waiting < 2 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}

	// Queue is now full (maxQueueSize=2); third waiter must fail fast with ErrQueueFull.
	if _, _, errFull := q.AcquireAny(context.Background(), []string{"cred-a"}); !errors.Is(errFull, ErrQueueFull) {
		t.Fatalf("expected ErrQueueFull, got %v", errFull)
	}

	// Cancel waiter 1; verify waiter 2 receives slot cleanly when rel0 releases.
	cancel1()
	time.Sleep(15 * time.Millisecond)
	rel0()
	wg.Wait()

	if !errors.Is(err1, context.Canceled) {
		t.Fatalf("expected waiter 1 context.Canceled, got %v", err1)
	}
	if err2 != nil || key2 != "cred-a" {
		t.Fatalf("expected waiter 2 to acquire cred-a, got key=%q err=%v", key2, err2)
	}
	rel2()

	// Verify zero slot leak after all releases.
	st := q.Stats()
	if st.ActiveTotal != 0 || st.Waiting != 0 {
		t.Fatalf("slot leak detected: %+v", st)
	}
}

func TestConcurrencyQueueTimeout(t *testing.T) {
	q := NewConcurrencyQueue(QueueConfig{
		MaxConcurrentPerCred: 1,
		MaxQueueSize:         5,
		QueueTimeout:         40 * time.Millisecond,
	})
	_, rel, err := q.AcquireAny(context.Background(), []string{"cred-a"})
	if err != nil {
		t.Fatal(err)
	}
	defer rel()

	_, _, err = q.AcquireAny(context.Background(), []string{"cred-a"})
	if !errors.Is(err, ErrQueueTimeout) {
		t.Fatalf("expected ErrQueueTimeout, got %v", err)
	}
	if q.Stats().TotalTimeouts != 1 {
		t.Fatalf("expected TotalTimeouts=1, got %d", q.Stats().TotalTimeouts)
	}
}

func TestConcurrencyQueueCancelRaceWithReleaseNoSlotLeak(t *testing.T) {
	q := NewConcurrencyQueue(QueueConfig{
		MaxConcurrentPerCred: 1,
		MaxQueueSize:         10,
		QueueTimeout:         2 * time.Second,
	})

	for iter := 0; iter < 300; iter++ {
		_, rel0, err := q.AcquireAny(context.Background(), []string{"cred-a"})
		if err != nil {
			t.Fatalf("iter %d: initial acquire failed: %v", iter, err)
		}

		ctx1, cancel1 := context.WithCancel(context.Background())
		var wg sync.WaitGroup
		wg.Add(2)

		go func() {
			defer wg.Done()
			_, rel1, err1 := q.AcquireAny(ctx1, []string{"cred-a"})
			if err1 == nil {
				rel1()
			}
		}()
		go func() {
			defer wg.Done()
			_, rel2, err2 := q.AcquireAny(context.Background(), []string{"cred-a"})
			if err2 != nil {
				t.Errorf("iter %d: waiter 2 failed: %v", iter, err2)
				return
			}
			rel2()
		}()

		deadline := time.Now().Add(time.Second)
		for q.Stats().Waiting < 2 && time.Now().Before(deadline) {
			time.Sleep(100 * time.Microsecond)
		}

		// Race cancel1() directly against rel0() to exercise the w.done==true branch in cancelWaiter.
		var raceWG sync.WaitGroup
		raceWG.Add(2)
		go func() {
			defer raceWG.Done()
			cancel1()
		}()
		go func() {
			defer raceWG.Done()
			rel0()
		}()
		raceWG.Wait()
		wg.Wait()

		st := q.Stats()
		if st.ActiveTotal != 0 || st.Waiting != 0 {
			t.Fatalf("iter %d: slot leak detected: %+v", iter, st)
		}
		relCheck, ok := q.TryAcquire("cred-a")
		if !ok {
			t.Fatalf("iter %d: TryAcquire returned false despite zero in-flight holders: %+v", iter, st)
		}
		relCheck()
	}
}
