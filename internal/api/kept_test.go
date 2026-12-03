package api

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestKeptGivesACurrentAnswerWhenItComesInTime(t *testing.T) {
	var k kept[int]
	n := 0
	load := func(context.Context) (int, error) { n++; return n, nil }
	for want := 1; want <= 3; want++ {
		got, at, err := k.get(context.Background(), 0, time.Second, load)
		if err != nil || got != want || time.Since(at) > time.Second {
			t.Fatalf("got %d (%v, read %v ago), want %d", got, err, time.Since(at), want)
		}
	}
	// Within "fresh" the last answer is given without asking.
	if got, _, _ := k.get(context.Background(), time.Minute, time.Second, load); got != 3 || n != 3 {
		t.Fatalf("fresh: got %d after %d loads, want 3 after 3", got, n)
	}
}

func TestKeptGivesTheLastAnswerWhenTheNextIsSlow(t *testing.T) {
	var k kept[string]
	release := make(chan struct{})
	slow := false
	load := func(context.Context) (string, error) {
		if slow {
			<-release
			return "new", nil
		}
		return "old", nil
	}
	if got, _, err := k.get(context.Background(), 0, time.Second, load); got != "old" || err != nil {
		t.Fatalf("first: %q, %v", got, err)
	}
	first := time.Now()
	slow = true
	start := time.Now()
	got, at, err := k.get(context.Background(), 0, 30*time.Millisecond, load)
	if err != nil || got != "old" {
		t.Fatalf("slow: %q, %v; want the last answer", got, err)
	}
	if took := time.Since(start); took > time.Second {
		t.Fatalf("waited %v for a slow answer", took)
	}
	if at.After(first) {
		t.Fatalf("the last answer is dated %v, after it was read (%v)", at, first)
	}
	// The slow answer is not lost: once it is there, it is the last one.
	close(release)
	deadline := time.Now().Add(2 * time.Second)
	for {
		if got, _, _ := k.get(context.Background(), time.Minute, time.Second, load); got == "new" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the slow answer never arrived")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestKeptWithoutALastAnswerWaitsOrFails(t *testing.T) {
	var k kept[int]
	boom := errors.New("disk on fire")
	if _, _, err := k.get(context.Background(), 0, time.Millisecond, func(context.Context) (int, error) { return 0, boom }); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the load's error", err)
	}
	// It waits past "wait" when there is nothing else to give...
	got, _, err := k.get(context.Background(), 0, time.Millisecond, func(context.Context) (int, error) {
		time.Sleep(50 * time.Millisecond)
		return 7, nil
	})
	if err != nil || got != 7 {
		t.Fatalf("got %d, %v; want 7", got, err)
	}
	// ...but only for as long as the caller does.
	var k2 kept[int]
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	release := make(chan struct{})
	defer close(release)
	if _, _, err := k2.get(ctx, 0, time.Millisecond, func(context.Context) (int, error) { <-release; return 1, nil }); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the caller's deadline", err)
	}
}

func TestKeptKeepsTheLastAnswerWhenAskingFails(t *testing.T) {
	var k kept[int]
	fail := false
	load := func(context.Context) (int, error) {
		if fail {
			return 0, errors.New("no")
		}
		return 5, nil
	}
	k.get(context.Background(), 0, time.Second, load)
	fail = true
	if got, _, err := k.get(context.Background(), 0, time.Second, load); err != nil || got != 5 {
		t.Fatalf("got %d, %v; want the last answer", got, err)
	}
}

func TestKeptAsksOnceForManyCallers(t *testing.T) {
	var k kept[int]
	var loads atomic.Int32
	release := make(chan struct{})
	load := func(context.Context) (int, error) { loads.Add(1); <-release; return 1, nil }
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got, _, err := k.get(context.Background(), 0, time.Second, load); err != nil || got != 1 {
				t.Errorf("got %d, %v", got, err)
			}
		}()
	}
	time.Sleep(30 * time.Millisecond)
	close(release)
	wg.Wait()
	if n := loads.Load(); n != 1 {
		t.Fatalf("%d loads for 20 callers at once, want 1", n)
	}
}

// What was read before a change must not come back after it: a device
// revoked while the list of devices was being read is not in the next list.
func TestKeptDropsWhatWasReadBeforeAChange(t *testing.T) {
	var k kept[string]
	k.get(context.Background(), 0, time.Second, func(context.Context) (string, error) { return "before", nil })

	started, release := make(chan struct{}), make(chan struct{})
	go k.get(context.Background(), 0, time.Millisecond, func(context.Context) (string, error) {
		close(started)
		<-release
		return "read before the change", nil
	})
	<-started
	k.drop() // the change
	done := make(chan string)
	go func() {
		got, _, _ := k.get(context.Background(), 0, time.Millisecond, func(context.Context) (string, error) { return "after", nil })
		done <- got
	}()
	if got := <-done; got != "after" {
		t.Fatalf("after the change got %q", got)
	}
	close(release)
	time.Sleep(20 * time.Millisecond)
	if got, _, _ := k.get(context.Background(), time.Minute, time.Second, nil); got != "after" {
		t.Fatalf("the answer read before the change replaced the one after it: %q", got)
	}
}

// Once a question is known to be slow, nobody waits for it again: callers
// that come while it is still being answered get the last answer at once.
func TestKeptDoesNotWaitAgainForASlowAnswer(t *testing.T) {
	var k kept[string]
	k.get(context.Background(), 0, time.Second, func(context.Context) (string, error) { return "old", nil })
	release := make(chan struct{})
	defer close(release)
	slow := func(context.Context) (string, error) { <-release; return "new", nil }
	const wait = 150 * time.Millisecond
	k.get(context.Background(), 0, wait, slow) // waits, gives up
	for i := 0; i < 3; i++ {
		start := time.Now()
		got, _, err := k.get(context.Background(), 0, wait, slow)
		if err != nil || got != "old" {
			t.Fatalf("got %q, %v", got, err)
		}
		if took := time.Since(start); took > wait/2 {
			t.Fatalf("caller %d waited %v for an answer already known to be slow", i+1, took)
		}
	}
}
