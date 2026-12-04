package search

import (
	"context"
	"sync"

	"github.com/LeoHChen/homebackup/internal/catalog"
)

// PhotoCollections is an immutable view over the library. Starring a picture
// only rebuilds the month lists, without re-reading files or resolving places.
type PhotoCollections struct {
	Timeline           *Timeline
	Favorites, Archive Timeline
	states             map[*Item]photoFlags
	stacks             map[string]visibleStack
}

type photoFlags struct{ favorite, archived bool }
type visibleStack struct {
	cover *Item
	count int
}

func (c *PhotoCollections) Favorite(it *Item) bool { return c.states[it].favorite }
func (c *PhotoCollections) Archived(it *Item) bool { return c.states[it].archived }

// TimelineStack describes the surviving stack when some members are archived.
func (c *PhotoCollections) TimelineStack(it *Item) *StackRef {
	if it.Stack == nil {
		return nil
	}
	if c.stacks == nil {
		return it.Stack
	}
	stack := c.stacks[it.Stack.ID]
	if stack.count < 2 {
		return nil
	}
	ref := *it.Stack
	ref.Count, ref.Cover = stack.count, stack.cover == it
	return &ref
}

type collectionCache struct {
	mu       sync.Mutex
	lib      *Library
	revision int64
	views    *PhotoCollections
}

func (s *Service) Collections(ctx context.Context, lib *Library) (*PhotoCollections, error) {
	c := &s.collections
	c.mu.Lock()
	defer c.mu.Unlock()
	rev, err := s.Engine.Catalog.PhotoStateRevision(ctx)
	if err != nil {
		return nil, err
	}
	if c.lib == lib && rev == c.revision {
		return c.views, nil
	}
	rows, err := s.Engine.Catalog.PhotoStates(ctx)
	if err != nil {
		return nil, err
	}
	c.views = buildCollections(lib, rows)
	c.lib, c.revision = lib, rev
	return c.views, nil
}

func buildCollections(lib *Library, rows map[string]catalog.PhotoState) *PhotoCollections {
	c := &PhotoCollections{Timeline: &lib.Timeline, states: make(map[*Item]photoFlags)}
	for _, it := range lib.Items {
		state := rows[it.File.SHA256]
		if it.Live != nil {
			video := rows[it.Live.SHA256]
			if state.Favorite == nil {
				state.Favorite = video.Favorite
			}
			if state.Archived == nil {
				state.Archived = video.Archived
			}
		}
		flags := photoFlags{favorite: it.ImportedFavorite, archived: state.Archived != nil && *state.Archived}
		if state.Favorite != nil {
			flags.favorite = *state.Favorite
		}
		if flags.favorite || flags.archived {
			c.states[it] = flags
		}
		if flags.favorite {
			c.Favorites.add(it)
			c.Favorites.Pictures++
		}
		if flags.archived {
			c.Archive.add(it)
			c.Archive.Pictures++
		}
	}
	if c.Archive.Pictures == 0 {
		return c
	}
	c.Timeline = &Timeline{}
	c.stacks = make(map[string]visibleStack)
	for _, it := range lib.Items {
		if it.Stack == nil || c.Archived(it) {
			continue
		}
		stack := c.stacks[it.Stack.ID]
		stack.count++
		if stack.cover == nil || it.Tile {
			stack.cover = it
		}
		c.stacks[it.Stack.ID] = stack
	}
	for _, it := range lib.Items {
		if c.Archived(it) {
			continue
		}
		c.Timeline.Pictures++
		if it.Stack == nil || c.stacks[it.Stack.ID].cover == it {
			c.Timeline.add(it)
		}
	}
	return c
}
