package search

import (
	"context"
	"image"
	_ "image/jpeg" // thumbnails are JPEG
	"math/bits"
	"os"
	"sort"
	"time"

	"golang.org/x/image/draw"
)

// A stack is a run of similar pictures taken moments apart: the three tries
// at a group photo, a burst, the same view reframed. A grid shows one of
// them with a "+2" and the rest on request, so every tile is a different
// moment.
//
// Two pictures taken one after the other belong together when they are at
// most stackGap apart and either look alike (fingerprints differ in at most
// stackHashBits bits) or are described alike (cosine of the centered caption
// embeddings at least stackSimilar). A stack grows along such links as long
// as each new picture still resembles the first one (stackAnchor), so a
// slow pan does not chain a whole walk into one stack.
//
// The thresholds were chosen on a real library of 14,000 photos: within
// three seconds the median caption similarity of neighbours is 0.86, after
// two minutes 0.34, and sampled stacks at these settings were all the same
// moment. They hide about a third of the tiles.
const (
	stackGap      = 60 * time.Second
	stackSimilar  = 0.70
	stackAnchor   = 0.50
	stackHashBits = 8
)

// StackRef says which stack an item is in.
type StackRef struct {
	// ID names the stack. It can change when pictures are added or removed.
	ID string
	// Count is how many pictures the stack has (at least 2).
	Count int
	// Cover is true for the picture shown for the whole stack.
	Cover bool
}

func (s *snapshot) buildStacks() {
	s.stacks = map[string][]*doc{}
	var dated []*doc
	for i := range s.docs {
		if d := &s.docs[i]; !d.meta.Taken.IsZero() {
			dated = append(dated, d)
		}
	}
	sort.Slice(dated, func(i, j int) bool {
		if !dated[i].meta.Taken.Equal(dated[j].meta.Taken) {
			return dated[i].meta.Taken.Before(dated[j].meta.Taken)
		}
		return dated[i].sha < dated[j].sha
	})
	alike := func(a, b *doc, min float64) bool {
		return s.mean != nil && len(a.vec) == len(s.mean) && len(b.vec) == len(s.mean) && a.model == b.model && dot(a.vec, b.vec) >= min
	}
	flush := func(run []*doc) {
		if len(run) < 2 {
			return
		}
		// The cover is the largest file: of several tries at one picture
		// the sharp one compresses worst. Ties go to the earliest.
		cover := run[0]
		for _, d := range run[1:] {
			if d.meta.Bytes > cover.meta.Bytes {
				cover = d
			}
		}
		id := run[0].sha[:min(16, len(run[0].sha))]
		for _, d := range run {
			d.stack = &StackRef{ID: id, Count: len(run), Cover: d == cover}
		}
		s.stacks[id] = run
	}
	var run []*doc
	for _, d := range dated {
		if len(run) > 0 {
			prev := run[len(run)-1]
			near := d.meta.Taken.Sub(prev.meta.Taken) <= stackGap
			sameLook := prev.meta.HasPHash && d.meta.HasPHash && bits.OnesCount64(prev.meta.PHash^d.meta.PHash) <= stackHashBits
			if near && (sameLook || (alike(prev, d, stackSimilar) && alike(run[0], d, stackAnchor))) {
				run = append(run, d)
				continue
			}
			flush(run)
		}
		run = append(run[:0:0], d)
	}
	flush(run)
}

func hitOf(d *doc, score float64) Hit {
	return Hit{SHA256: d.sha, Labels: d.labels, Score: score, Stack: d.stack, Taken: d.meta.Taken}
}

// StackOf returns the stack of each of the given items that is in one.
func (ix *Index) StackOf(ctx context.Context, shas []string) (map[string]StackRef, error) {
	snap, err := ix.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]StackRef{}
	for _, sha := range shas {
		if d := snap.bySHA[sha]; d != nil && d.stack != nil {
			out[sha] = *d.stack
		}
	}
	return out, nil
}

// StackMembers returns the pictures of a stack in the order they were taken.
func (ix *Index) StackMembers(ctx context.Context, id string) ([]Hit, error) {
	snap, err := ix.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	var out []Hit
	for _, d := range snap.stacks[id] {
		out = append(out, hitOf(d, 0))
	}
	return out, nil
}

// Fingerprint returns the difference hash of the JPEG at path: the picture
// is reduced to 9x8 grey pixels and each bit says whether a pixel is
// brighter than its right neighbour. Resizing and recompressing change few
// bits; a different picture changes about half.
func Fingerprint(path string) (uint64, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	img, _, err := image.Decode(f)
	if err != nil {
		return 0, err
	}
	small := image.NewGray(image.Rect(0, 0, 9, 8))
	draw.ApproxBiLinear.Scale(small, small.Bounds(), img, img.Bounds(), draw.Src, nil)
	var h uint64
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			h <<= 1
			if small.GrayAt(x, y).Y > small.GrayAt(x+1, y).Y {
				h |= 1
			}
		}
	}
	return h, nil
}
