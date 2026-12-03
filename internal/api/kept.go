package api

import (
	"context"
	"sync"
	"time"
)

// keptWait is how long a request waits for a current answer before it
// takes the last one, and keptLoadLimit how long one attempt to get a
// current answer may run.
const (
	keptWait      = 2 * time.Second
	keptLoadLimit = 5 * time.Minute
)

// kept holds the last answer to a question that is usually quick to ask
// but can take minutes: one for the catalog while its disk is busy with
// something else. Every request still asks, so on a healthy server answers
// are as current as without it. What changes is a slow day: requests share
// one question instead of queueing one each, and a request that would have
// waited minutes gets the last answer after keptWait, with its age.
//
// The zero value is ready to use.
type kept[T any] struct {
	mu  sync.Mutex
	val T
	at  time.Time // when val was read; zero when there is none
	gen int       // goes up whenever val is dropped
	run *keptRun[T]
}

type keptRun[T any] struct {
	gen     int
	started time.Time
	done    chan struct{}
	val     T
	at      time.Time
	err     error
}

// get returns the answer of load if it comes within wait of being asked
// for, and otherwise the last answer; the time says when the answer was
// read. Without a last
// answer it waits for load for as long as ctx allows, and returns load's
// error or the context's. A last answer younger than fresh is returned
// without asking again: for questions asked many times a second.
func (k *kept[T]) get(ctx context.Context, fresh, wait time.Duration, load func(context.Context) (T, error)) (T, time.Time, error) {
	k.mu.Lock()
	if fresh > 0 && !k.at.IsZero() && time.Since(k.at) < fresh {
		defer k.mu.Unlock()
		return k.val, k.at, nil
	}
	run := k.run
	if run == nil || run.gen != k.gen {
		run = &keptRun[T]{gen: k.gen, started: time.Now(), done: make(chan struct{})}
		k.run = run
		go func() {
			// Not the caller's context: the answer is for everyone who
			// asks, and a caller that gives up must not take it away.
			lctx, cancel := context.WithTimeout(context.Background(), keptLoadLimit)
			defer cancel()
			v, err := load(lctx)
			k.mu.Lock()
			run.val, run.err, run.at = v, err, time.Now()
			if err == nil && run.gen == k.gen {
				k.val, k.at = v, run.at
			}
			if k.run == run {
				k.run = nil
			}
			k.mu.Unlock()
			close(run.done)
		}()
	}
	old, at := k.val, k.at
	k.mu.Unlock()

	var timeout <-chan time.Time
	if !at.IsZero() {
		// The wait counts from when the question was asked, not from when
		// this caller joined: once it is known to be slow, nobody waits.
		left := wait - time.Since(run.started)
		if left <= 0 {
			select {
			case <-run.done:
			default:
				return old, at, nil
			}
		}
		t := time.NewTimer(max(left, 0))
		defer t.Stop()
		timeout = t.C
	}
	select {
	case <-run.done:
		if run.err == nil {
			return run.val, run.at, nil
		}
		if !at.IsZero() {
			return old, at, nil
		}
		var zero T
		return zero, time.Time{}, run.err
	case <-timeout:
		return old, at, nil
	case <-ctx.Done():
		if !at.IsZero() {
			return old, at, nil
		}
		var zero T
		return zero, time.Time{}, ctx.Err()
	}
}

// drop forgets the last answer, so that the next request waits for a
// current one. Call it after changing what the answer depends on.
func (k *kept[T]) drop() {
	k.mu.Lock()
	var zero T
	k.val, k.at = zero, time.Time{}
	k.gen++
	k.mu.Unlock()
}
