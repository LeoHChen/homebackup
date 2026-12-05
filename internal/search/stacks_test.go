package search

import (
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// lookOf makes a look whose structure is a wave of the given phase: equal
// phases look the same, phases a quarter turn apart are unrelated.
func lookOf(phase float64) []byte {
	l := make([]byte, lookLen)
	for i := 0; i < lookGrid*lookGrid; i++ {
		l[i] = byte(int8(math.Round(100 * math.Sin(float64(i)*0.7+phase))))
	}
	for i := lookGrid * lookGrid; i < lookLen; i++ {
		l[i] = 128
	}
	return l
}

func TestStackOfEmptySelectionDoesNotReadIndex(t *testing.T) {
	idx, err := OpenIndex(filepath.Join(t.TempDir(), "search.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := idx.Close(); err != nil {
		t.Fatal(err)
	}
	stacks, err := idx.StackOf(context.Background(), nil)
	if err != nil || stacks == nil || len(stacks) != 0 {
		t.Fatalf("empty selection returned stacks %v, error %v", stacks, err)
	}
}

func TestBuildStacks(t *testing.T) {
	t0 := time.Date(2026, 7, 1, 15, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	a, b := normalize([]float32{1, 0, 0}), normalize([]float32{0, 1, 0})
	drift := normalize([]float32{0.8, 0.6, 0}) // 0.8 to a
	far := normalize([]float32{0.2, 0.98, 0})  // 0.2 to a: no longer like the first picture
	mk := func(sha string, taken time.Time, vec []float32, phase float64, size int64) doc {
		return doc{sha: sha, vec: vec, model: "m", meta: Meta{Taken: taken, Look: lookOf(phase), Bytes: size}}
	}
	s := &snapshot{mean: []float32{0, 0, 0}, docs: []doc{
		// Two tries the model called the same shot, then a third that is nearly the same frame as the second.
		mk("aaaa1", at(0), a, 0, 100), mk("aaaa2", at(4), a, 1.5, 300), mk("aaaa3", at(9), a, 1.5, 200),
		// A burst: the same frame, whatever the captions say.
		mk("bbbb1", at(100), a, 3, 10), mk("bbbb2", at(100), b, 3, 10),
		// Described exactly alike and seconds apart, but they look different and nobody
		// has confirmed they are one shot: two people at the same booth. Not stacked.
		mk("cccc1", at(300), a, 0, 10), mk("cccc2", at(305), a, 1.5, 10),
		// The model looked and said no.
		mk("dddd1", at(500), a, 0, 10), mk("dddd2", at(505), a, 1.5, 10),
		// The model said yes, but they were taken ten minutes apart: another moment.
		mk("eeee1", at(1000), a, 0, 10), mk("eeee2", at(1600), a, 1.5, 10),
		// A pan: each step is "the same shot" as the one before, but the third is no longer like the first.
		mk("ffff1", at(2000), a, 0, 10), mk("ffff2", at(2010), drift, 1.5, 10), mk("ffff3", at(2020), far, 3, 10),
		// No capture time: never stacked.
		{sha: "gggg1", vec: a, model: "m", meta: Meta{Look: lookOf(0)}}, {sha: "gggg2", vec: a, model: "m", meta: Meta{Look: lookOf(0)}},
	}}
	s.buildStacks(map[Pair]bool{
		PairOf("aaaa2", "aaaa1"): true, // order of the two does not matter
		PairOf("dddd1", "dddd2"): false,
		PairOf("eeee1", "eeee2"): true,
		PairOf("ffff1", "ffff2"): true, PairOf("ffff2", "ffff3"): true,
	})
	got := map[string]StackRef{}
	for _, d := range s.docs {
		if d.stack != nil {
			got[d.sha] = *d.stack
		}
	}
	want := map[string]StackRef{
		"aaaa1": {"aaaa1", 3, false}, "aaaa2": {"aaaa1", 3, true}, "aaaa3": {"aaaa1", 3, false},
		"bbbb1": {"bbbb1", 2, true}, "bbbb2": {"bbbb1", 2, false},
		"ffff1": {"ffff1", 2, true}, "ffff2": {"ffff1", 2, false},
	}
	if len(got) != len(want) {
		t.Errorf("stacked %d items, want %d: %v", len(got), len(want), got)
	}
	for sha, w := range want {
		if got[sha] != w {
			t.Errorf("%s: stack = %+v, want %+v", sha, got[sha], w)
		}
	}
	// Results hold one picture per stack: the best-ranked one.
	hits := oncePerStack([]Hit{{SHA256: "aaaa3", Stack: s.docs[2].stack}, {SHA256: "dddd1"}, {SHA256: "aaaa1", Stack: s.docs[0].stack}})
	if len(hits) != 2 || hits[0].SHA256 != "aaaa3" || hits[1].SHA256 != "dddd1" {
		t.Errorf("oncePerStack = %+v", hits)
	}
}

func TestPairsToJudgeAndVerdicts(t *testing.T) {
	idx, err := OpenIndex(filepath.Join(t.TempDir(), "search.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer idx.Close()
	ctx := context.Background()
	taken := time.Date(2026, 7, 1, 15, 23, 49, 0, time.UTC)
	put := func(sha string, after int, phase float64, size int64, tags ...string) {
		t.Helper()
		m := Meta{Taken: taken.Add(time.Duration(after) * time.Second), Look: lookOf(phase), Bytes: size}
		if err := idx.Put(ctx, Entry{SHA256: sha, Labels: Labels{Caption: "c", Tags: tags}, IndexedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		if err := idx.SetMeta(ctx, sha, m); err != nil {
			t.Fatal(err)
		}
	}
	put("one", 0, 0, 10, "beach")
	put("two", 2, 0.5, 20, "dog") // looks a good deal like "one" (correlation 0.88), not the same frame
	put("three", 4, 0.5, 5)       // the same frame as "two"
	put("four", 6, 2.1, 5)        // looks unrelated
	put("late", 600, 0.5, 5)      // ten minutes on
	if err := idx.Put(ctx, Entry{SHA256: "solo", Labels: Labels{Caption: "c", Tags: []string{"beach"}}, IndexedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	// A file whose facts were read by an older version is read again.
	if _, err := idx.db.Exec(`UPDATE file_meta SET ver = 1 WHERE sha256 = 'four'`); err != nil {
		t.Fatal(err)
	}
	if vers, err := idx.MetaVersions(ctx); err != nil || vers["one"] != MetaCurrent || vers["four"] >= MetaCurrent || vers["solo"] != 0 {
		t.Errorf("MetaVersions = %v, %v", vers, err)
	}

	// Only "one"/"two" needs the model: "two"/"three" is settled by looks, the others cannot be one shot.
	pairs, err := idx.PairsToJudge(ctx, 10)
	if err != nil || len(pairs) != 1 || pairs[0] != PairOf("two", "one") {
		t.Fatalf("PairsToJudge = %v, %v", pairs, err)
	}
	st, _ := idx.StackOf(ctx, []string{"one", "two", "three", "four", "late"})
	if len(st) != 2 || st["two"].Count != 2 || !st["two"].Cover {
		t.Fatalf("before the verdict only the same frames are stacked: %+v", st)
	}
	if err := idx.SetPairVerdict(ctx, pairs[0], true, "m"); err != nil {
		t.Fatal(err)
	}
	if pairs, _ := idx.PairsToJudge(ctx, 10); len(pairs) != 0 {
		t.Errorf("a judged pair is not asked about again: %v", pairs)
	}
	// The snapshot notices the verdict.
	st, _ = idx.StackOf(ctx, []string{"one", "two", "three", "four", "late", "solo", "unknown"})
	if len(st) != 3 || st["one"].Count != 3 || !st["two"].Cover || st["one"].Cover {
		t.Fatalf("after the verdict: %+v", st)
	}
	members, _ := idx.StackMembers(ctx, st["one"].ID)
	if len(members) != 3 || members[0].SHA256 != "one" || !members[0].Taken.Equal(taken) {
		t.Errorf("members = %+v", members)
	}
	if m, _ := idx.StackMembers(ctx, "nope"); len(m) != 0 {
		t.Errorf("unknown stack: %v", m)
	}
	// By tag: one result per stack, and of the stack a picture that has the tag.
	hits, _ := idx.WithTag(ctx, "beach", "")
	if len(hits) != 2 {
		t.Fatalf("WithTag = %+v", hits)
	}
	for _, h := range hits {
		if h.SHA256 == "two" || h.SHA256 == "three" {
			t.Errorf("the stack is shown by a picture without the tag")
		}
	}
	// A "no" keeps a pair apart and is remembered.
	if err := idx.SetPairVerdict(ctx, PairOf("one", "two"), false, "m"); err != nil {
		t.Fatal(err)
	}
	if st, _ := idx.StackOf(ctx, []string{"one", "two", "three"}); len(st) != 2 || st["two"].Count != 2 {
		t.Errorf("after a no: %+v", st)
	}
}

func TestLook(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, w, h, quality int, at func(x, y int) color.Color) string {
		img := image.NewRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				img.Set(x, y, at(x*256/w, y*256/h))
			}
		}
		p := filepath.Join(dir, name)
		f, _ := os.Create(p)
		defer f.Close()
		if err := jpeg.Encode(f, img, &jpeg.Options{Quality: quality}); err != nil {
			t.Fatal(err)
		}
		return p
	}
	scene := func(x, y int) color.Color { // a bright sun top left over a dark hill
		d := math.Hypot(float64(x-60), float64(y-60))
		if d < 40 {
			return color.RGBA{250, 220, 120, 255}
		}
		if y > 150+x/8 {
			return color.RGBA{30, 60, 30, 255}
		}
		return color.RGBA{90, 140, 220, 255}
	}
	shifted := func(x, y int) color.Color { return scene(x+6, y+4) } // the camera moved a little
	other := func(x, y int) color.Color {                            // stripes: another picture
		if (x/32)%2 == 0 {
			return color.RGBA{200, 40, 40, 255}
		}
		return color.RGBA{240, 240, 240, 255}
	}
	a, err := Look(write("a.jpg", 256, 192, 90, scene))
	if err != nil || len(a) != lookLen {
		t.Fatalf("Look: %d bytes, %v", len(a), err)
	}
	b, _ := Look(write("b.jpg", 128, 96, 40, scene)) // smaller and recompressed
	c, _ := Look(write("c.jpg", 256, 192, 90, shifted))
	d, _ := Look(write("d.jpg", 256, 192, 90, other))
	flat, _ := Look(write("flat.jpg", 64, 64, 90, func(x, y int) color.Color { return color.Gray{128} }))
	if st, col, ok := lookAlike(a, b); !ok || st < 0.98 || col < 0.9 {
		t.Errorf("the same picture resized: structure %.2f colour %.2f", st, col)
	}
	if st, col, _ := lookAlike(a, c); st < lookSameStructure || col < lookSameColor {
		t.Errorf("a slightly moved camera: structure %.2f colour %.2f, want the same look", st, col)
	}
	if st, _, _ := lookAlike(a, d); st > plausibleStructure {
		t.Errorf("a different picture: structure %.2f", st)
	}
	if _, _, ok := lookAlike(a, flat); ok {
		t.Error("a flat picture has no structure to compare")
	}
	if _, _, ok := lookAlike(a, nil); ok {
		t.Error("a missing look compares to nothing")
	}
	if _, err := Look(filepath.Join(dir, "missing.jpg")); err == nil {
		t.Error("missing file should fail")
	}
}
