package search

import (
	"context"
	"database/sql"
	"image"
	_ "image/jpeg" // thumbnails are JPEG
	"math"
	"os"
	"sort"
	"time"

	"golang.org/x/image/draw"
)

// A stack is a run of retakes: the three tries at a group photo, a burst,
// the same view framed again. A grid shows one of them with a "+2" and the
// rest on request, so every tile is a different picture.
//
// Being taken close together and being described alike is not enough: two
// different people at the same booth, or two exhibits in one room, read the
// same in a caption. So two pictures taken one after the other, at most
// stackGap apart, are stacked only when
//
//   - they look nearly identical (sameLook), or
//   - the vision model has looked at both and says they are retakes of one
//     shot (a stored verdict, see Indexer.JudgePairs).
//
// Only pairs that could plausibly be retakes are shown to the model
// (plausible); the rest are left apart without asking.
//
// The numbers come from a real library of 14,000 photos: of the pairs an
// earlier rule stacked on similar captions alone, a fifth did not look
// alike at all; frames with a luminance correlation of 0.9 and up were
// retakes; and the model called "same" only pairs with caption similarity
// 0.7 or more.
const (
	stackGap = 60 * time.Second
	// sameLook: nearly the same frame.
	lookSameStructure = 0.90
	lookSameColor     = 0.60
	// plausible: worth asking the model about.
	plausibleCaption   = 0.60
	plausibleStructure = 0.50
	// A run keeps to its first picture: later ones must still be described
	// somewhat like it, so a slow pan does not chain a walk into one stack.
	stackAnchor = 0.50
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

// Pair names two items in a fixed order, so a verdict is found whichever
// way round it is asked for.
type Pair struct{ A, B string }

// PairOf returns the pair of two content hashes.
func PairOf(a, b string) Pair {
	if b < a {
		a, b = b, a
	}
	return Pair{a, b}
}

// dated returns the photos that say when they were taken, in that order. A
// video is never one of several tries at a picture.
func (s *snapshot) dated() []*doc {
	var dated []*doc
	for i := range s.docs {
		if d := &s.docs[i]; !d.meta.Taken.IsZero() && !d.meta.Video {
			dated = append(dated, d)
		}
	}
	sort.Slice(dated, func(i, j int) bool {
		if !dated[i].meta.Taken.Equal(dated[j].meta.Taken) {
			return dated[i].meta.Taken.Before(dated[j].meta.Taken)
		}
		return dated[i].sha < dated[j].sha
	})
	return dated
}

// captionAlike is the cosine of two centered caption embeddings, or -1 when
// they cannot be compared (too small a library, different models).
func (s *snapshot) captionAlike(a, b *doc) float64 {
	if s.mean == nil || len(a.vec) != len(s.mean) || len(b.vec) != len(s.mean) || a.model != b.model {
		return -1
	}
	return dot(a.vec, b.vec)
}

func sameLook(a, b *doc) bool {
	st, col, ok := lookAlike(a.meta.Look, b.meta.Look)
	return ok && st >= lookSameStructure && col >= lookSameColor
}

// plausible reports whether two neighbours might be retakes of one shot, so
// that it is worth the model's time to look.
func (s *snapshot) plausible(a, b *doc) bool {
	if st, _, ok := lookAlike(a.meta.Look, b.meta.Look); ok && st >= plausibleStructure {
		return true
	}
	return s.captionAlike(a, b) >= plausibleCaption
}

func (s *snapshot) buildStacks(verdicts map[Pair]bool) {
	s.stacks = map[string][]*doc{}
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
	for _, d := range s.dated() {
		if len(run) > 0 {
			prev := run[len(run)-1]
			if d.meta.Taken.Sub(prev.meta.Taken) <= stackGap {
				same := sameLook(prev, d) || verdicts[PairOf(prev.sha, d.sha)]
				// The anchor only applies when captions can be compared.
				if anchor := s.captionAlike(run[0], d); same && (anchor < 0 || anchor >= stackAnchor || sameLook(run[0], d)) {
					run = append(run, d)
					continue
				}
			}
			flush(run)
		}
		run = append(run[:0:0], d)
	}
	flush(run)
}

// PairsToJudge returns up to limit pairs of neighbouring pictures that
// might be retakes of one shot and have no verdict yet.
func (ix *Index) PairsToJudge(ctx context.Context, limit int) ([]Pair, error) {
	snap, err := ix.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	verdicts, err := pairVerdicts(ctx, ix.rd)
	if err != nil {
		return nil, err
	}
	var out []Pair
	dated := snap.dated()
	for i := 1; i < len(dated) && len(out) < limit; i++ {
		a, b := dated[i-1], dated[i]
		if b.meta.Taken.Sub(a.meta.Taken) > stackGap || sameLook(a, b) || !snap.plausible(a, b) {
			continue
		}
		p := PairOf(a.sha, b.sha)
		if _, judged := verdicts[p]; !judged {
			out = append(out, p)
		}
	}
	return out, nil
}

// SetPairVerdict stores whether the model found two pictures to be retakes
// of one shot.
func (ix *Index) SetPairVerdict(ctx context.Context, p Pair, same bool, model string) error {
	_, err := ix.db.ExecContext(ctx, `INSERT INTO pair_verdicts (a, b, same, model) VALUES (?, ?, ?, ?)
		ON CONFLICT (a, b) DO UPDATE SET same = excluded.same, model = excluded.model`, p.A, p.B, same, model)
	return err
}

type queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func pairVerdicts(ctx context.Context, db queryer) (map[Pair]bool, error) {
	rows, err := db.QueryContext(ctx, `SELECT a, b, same FROM pair_verdicts`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[Pair]bool{}
	for rows.Next() {
		var p Pair
		var same bool
		if err := rows.Scan(&p.A, &p.B, &same); err != nil {
			return nil, err
		}
		out[p] = same
	}
	return out, rows.Err()
}

func hitOf(d *doc, score float64) Hit {
	return Hit{SHA256: d.sha, Labels: d.labels, Score: score, Stack: d.stack, Taken: d.meta.Taken}
}

// StackOf returns the stack of each of the given items that is in one.
func (ix *Index) StackOf(ctx context.Context, shas []string) (map[string]StackRef, error) {
	out := map[string]StackRef{}
	if len(shas) == 0 {
		return out, nil
	}
	snap, err := ix.snapshot(ctx)
	if err != nil {
		return nil, err
	}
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

// A look is a small description of how a picture looks, made from its
// thumbnail: lookGrid x lookGrid luminance values with the mean removed and
// scaled to unit length (the structure), followed by an 8 x 8 grid of RGB
// colours (the palette and where it sits).
const (
	lookGrid  = 16
	lookColor = 8
	lookLen   = lookGrid*lookGrid + lookColor*lookColor*3
)

// Look describes the JPEG at path.
func Look(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	img, _, err := image.Decode(f)
	if err != nil {
		return nil, err
	}
	// BiLinear averages over the source area when shrinking, so the grid
	// holds the mean of each cell rather than one sampled pixel.
	grey := image.NewGray(image.Rect(0, 0, lookGrid, lookGrid))
	draw.BiLinear.Scale(grey, grey.Bounds(), img, img.Bounds(), draw.Src, nil)
	var mean float64
	for _, v := range grey.Pix {
		mean += float64(v)
	}
	mean /= float64(len(grey.Pix))
	var norm float64
	for _, v := range grey.Pix {
		norm += (float64(v) - mean) * (float64(v) - mean)
	}
	norm = math.Sqrt(norm)
	out := make([]byte, 0, lookLen)
	for _, v := range grey.Pix {
		q := 0.0
		if norm > 1 { // a flat picture has no structure to compare
			q = (float64(v) - mean) / norm * 127 * 4 // most values are small: use the range
		}
		out = append(out, byte(int8(math.Max(-127, math.Min(127, math.Round(q))))))
	}
	col := image.NewRGBA(image.Rect(0, 0, lookColor, lookColor))
	draw.BiLinear.Scale(col, col.Bounds(), img, img.Bounds(), draw.Src, nil)
	for i := 0; i < len(col.Pix); i += 4 {
		out = append(out, col.Pix[i], col.Pix[i+1], col.Pix[i+2])
	}
	return out, nil
}

// lookAlike compares two looks. structure is the correlation of the
// luminance grids (1 for the same frame, about 0 for unrelated pictures);
// color is 1 for the same colours in the same places, falling to 0 at a
// mean difference of a quarter of the range.
func lookAlike(a, b []byte) (structure, color float64, ok bool) {
	if len(a) != lookLen || len(b) != lookLen {
		return 0, 0, false
	}
	var ab, aa, bb float64
	for i := 0; i < lookGrid*lookGrid; i++ {
		x, y := float64(int8(a[i])), float64(int8(b[i]))
		ab += x * y
		aa += x * x
		bb += y * y
	}
	if aa == 0 || bb == 0 {
		return 0, 0, false
	}
	var diff float64
	for i := lookGrid * lookGrid; i < lookLen; i++ {
		diff += math.Abs(float64(a[i]) - float64(b[i]))
	}
	diff /= float64(lookColor*lookColor*3) * 255
	return ab / math.Sqrt(aa*bb), 1 - 4*diff, true
}

// Placeholder returns a 4 x 4 grid of RGB colours (48 bytes) cut down from
// a look: enough to paint a blurred stand-in before the thumbnail arrives.
func Placeholder(look []byte) []byte {
	if len(look) != lookLen {
		return nil
	}
	col := look[lookGrid*lookGrid:]
	out := make([]byte, 0, 48)
	for y := 0; y < lookColor; y += 2 {
		for x := 0; x < lookColor; x += 2 {
			for c := 0; c < 3; c++ {
				sum := 0
				for _, o := range [][2]int{{0, 0}, {1, 0}, {0, 1}, {1, 1}} {
					sum += int(col[((y+o[1])*lookColor+x+o[0])*3+c])
				}
				out = append(out, byte(sum/4))
			}
		}
	}
	return out
}
