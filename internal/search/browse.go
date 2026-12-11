package search

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

// Browser serves the last complete photo library while imports and indexing
// continue. A burst of readers requests at most one background refresh.
type Browser struct {
	service      *Service
	publish      sync.Mutex // serialize collection edits with publication of a new library
	current      atomic.Pointer[browseView]
	demand       chan struct{}
	peopleDemand atomic.Bool
}

type browseView struct {
	owner       *Browser
	snap        *snapshot
	summary     func() *Summary
	library     *Library
	collections *PhotoCollections
	stacks      map[string]*StackRef
}

func NewBrowser(ctx context.Context, service *Service) (*Browser, error) {
	b := &Browser{service: service, demand: make(chan struct{}, 1)}
	if err := b.refresh(ctx); err != nil {
		return nil, err
	}
	return b, nil
}

func (b *Browser) refresh(ctx context.Context) error {
	snap, err := b.service.Index.snapshot(ctx)
	if err != nil {
		return err
	}
	lib, err := b.service.libraryFor(ctx, snap)
	if err != nil {
		return err
	}
	b.publish.Lock()
	defer b.publish.Unlock()
	if old := b.current.Load(); old != nil && old.library == lib {
		return b.reloadCollections(ctx, old)
	}
	v := &browseView{owner: b, snap: snap, library: lib, summary: sync.OnceValue(func() *Summary { return lib.summary(snap) }), stacks: make(map[string]*StackRef)}
	for _, members := range snap.stacks {
		for _, d := range members {
			v.stacks[d.sha] = d.stack
		}
	}
	return b.reloadCollections(ctx, v)
}

// ReloadCollections makes a committed owner edit visible before the HTTP
// mutation returns, even when an index refresh is in progress.
func (b *Browser) ReloadCollections(ctx context.Context) error {
	b.publish.Lock()
	defer b.publish.Unlock()
	return b.reloadCollections(ctx, b.current.Load())
}

func (b *Browser) reloadCollections(ctx context.Context, v *browseView) error {
	views, err := b.service.Collections(ctx, v.library)
	if err != nil {
		return err
	}
	if views != v.collections {
		next := *v
		next.collections = views
		b.current.Store(&next)
	}
	return nil
}

func (b *Browser) Collections() *PhotoCollections { return b.view().collections }

func (b *Browser) view() *browseView {
	select {
	case b.demand <- struct{}{}:
	default:
	}
	return b.current.Load()
}

// ReadContext pins the library and its matching AI snapshot for a dashboard
// GET. Indexers and owner mutations continue to use the current database.
func (b *Browser) ReadContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, b.service.Index, b.view())
}

func (ix *Index) browsing(ctx context.Context) *browseView {
	v, _ := ctx.Value(ix).(*browseView)
	return v
}

func (b *Browser) refreshPeople(ctx context.Context) {
	if _, err := b.service.Index.People(ctx); err != nil && ctx.Err() == nil {
		b.service.Log.Warn("could not refresh people for browsing", "err", err)
	}
}

func (b *Browser) Library() *Library { return b.view().library }

func (b *Browser) StackOf(shas []string) map[string]StackRef {
	view := b.view()
	out := make(map[string]StackRef)
	for _, sha := range shas {
		if ref := view.stacks[sha]; ref != nil {
			out[sha] = *ref
		}
	}
	return out
}

// Run spaces checks from the end of the previous build, even under load.
// Discard accumulated demand before the check. Idle browsers do no polling.
func (b *Browser) Run(ctx context.Context) {
	b.refreshPeople(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Minute):
		}
		select {
		case <-ctx.Done():
			return
		case <-b.demand:
		}
		if err := b.refresh(ctx); err != nil && ctx.Err() == nil {
			b.service.Log.Warn("could not refresh photo browser", "err", err)
		}
		if b.peopleDemand.Swap(false) && ctx.Err() == nil {
			b.refreshPeople(ctx)
		}
	}
}
