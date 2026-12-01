package search

import (
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"math/bits"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestBuildStacks(t *testing.T) {
	t0 := time.Date(2026, 7, 1, 15, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	a, b := normalize([]float32{1, 0, 0}), normalize([]float32{0, 1, 0})
	near := normalize([]float32{0.9, 0.3, 0})  // like a (0.95), unlike b
	drift := normalize([]float32{0.8, 0.6, 0}) // 0.8 to a, 0.75 to far
	far := normalize([]float32{0.2, 0.98, 0})  // 0.2 to a: too far from the first picture
	mk := func(sha string, taken time.Time, vec []float32, hash uint64, size int64) doc {
		return doc{sha: sha, vec: vec, model: "m", meta: Meta{Taken: taken, PHash: hash, HasPHash: true, Bytes: size}}
	}
	const h1, h2, h3 = 0x0F0F0F0F0F0F0F0F, 0xF0F0F0F0F0F0F0F0, 0x00FF00FF00FF00FF
	s := &snapshot{mean: []float32{0, 0, 0}, docs: []doc{
		// Three tries at one picture; the middle one is the largest file.
		mk("aaaa1", at(0), a, h1, 100), mk("aaaa2", at(4), near, h2, 300), mk("aaaa3", at(9), a, h3, 200),
		// Same second, described differently, but pixel for pixel alike: a burst.
		mk("bbbb1", at(100), a, h1, 10), mk("bbbb2", at(100), b, h1^0b111, 10),
		// Alike but ten minutes later: another moment.
		mk("cccc1", at(700), a, h2, 10),
		// A different picture seconds after: not grouped.
		mk("dddd1", at(705), b, h3, 10),
		// A pan: each resembles the one before, the third no longer the first.
		mk("eeee1", at(2000), a, h1, 10), mk("eeee2", at(2010), drift, h2, 10), mk("eeee3", at(2020), far, h3, 10),
		// No capture time: never grouped, however alike.
		{sha: "ffff1", vec: a, model: "m"}, {sha: "ffff2", vec: a, model: "m"},
	}}
	s.buildStacks()
	got := map[string]StackRef{}
	for _, d := range s.docs {
		if d.stack != nil {
			got[d.sha] = *d.stack
		}
	}
	want := map[string]StackRef{
		"aaaa1": {"aaaa1", 3, false}, "aaaa2": {"aaaa1", 3, true}, "aaaa3": {"aaaa1", 3, false},
		"bbbb1": {"bbbb1", 2, true}, "bbbb2": {"bbbb1", 2, false},
		"eeee1": {"eeee1", 2, true}, "eeee2": {"eeee1", 2, false},
	}
	if len(got) != len(want) {
		t.Errorf("stacked %d items, want %d: %v", len(got), len(want), got)
	}
	for sha, w := range want {
		if got[sha] != w {
			t.Errorf("%s: stack = %+v, want %+v", sha, got[sha], w)
		}
	}
	if len(s.stacks) != 3 || len(s.stacks["aaaa1"]) != 3 || s.stacks["aaaa1"][2].sha != "aaaa3" {
		t.Errorf("stacks = %v", s.stacks)
	}
	// Results hold one picture per stack: the best-ranked one.
	hits := oncePerStack([]Hit{{SHA256: "aaaa3", Stack: s.docs[2].stack}, {SHA256: "dddd1"}, {SHA256: "aaaa1", Stack: s.docs[0].stack}})
	if len(hits) != 2 || hits[0].SHA256 != "aaaa3" || hits[1].SHA256 != "dddd1" {
		t.Errorf("oncePerStack = %+v", hits)
	}
}

func TestMetaRoundTripAndStackLookups(t *testing.T) {
	idx, err := OpenIndex(filepath.Join(t.TempDir(), "search.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer idx.Close()
	ctx := context.Background()
	taken := time.Date(2026, 7, 1, 15, 23, 49, 0, time.UTC)
	put := func(sha string, m Meta, tags ...string) {
		t.Helper()
		if err := idx.Put(ctx, Entry{SHA256: sha, Labels: Labels{Caption: "c", Tags: tags}, IndexedAt: time.Now(), Meta: m}); err != nil {
			t.Fatal(err)
		}
	}
	put("one", Meta{Taken: taken, PHash: 1 << 63, HasPHash: true, Bytes: 10}, "beach") // the top bit survives storage
	put("two", Meta{Taken: taken.Add(2 * time.Second), PHash: 1<<63 | 3, HasPHash: true, Bytes: 20}, "dog")
	put("solo", Meta{}, "beach")
	if need, _ := idx.NeedsMeta(ctx, "one"); need {
		t.Error("a new entry has its meta")
	}
	// An entry from before capture times were kept.
	if _, err := idx.db.Exec(`UPDATE media SET taken = NULL, phash = NULL, meta_done = 0 WHERE sha256 = 'two'`); err != nil {
		t.Fatal(err)
	}
	if st, _ := idx.StackOf(ctx, []string{"one", "two"}); len(st) != 0 {
		t.Errorf("no stack without a capture time: %v", st)
	}
	if need, _ := idx.NeedsMeta(ctx, "two"); !need {
		t.Error("old entry should need meta")
	}
	if err := idx.SetMeta(ctx, "two", Meta{Taken: taken.Add(2 * time.Second), PHash: 1<<63 | 3, HasPHash: true, Bytes: 20}); err != nil {
		t.Fatal(err)
	}
	// The snapshot notices the change and stacks the two.
	st, err := idx.StackOf(ctx, []string{"one", "two", "solo", "unknown"})
	if err != nil || len(st) != 2 || st["one"].Count != 2 || !st["two"].Cover || st["one"].Cover {
		t.Fatalf("StackOf = %+v, %v", st, err)
	}
	members, _ := idx.StackMembers(ctx, st["one"].ID)
	if len(members) != 2 || members[0].SHA256 != "one" || !members[0].Taken.Equal(taken) {
		t.Errorf("members = %+v", members)
	}
	if m, _ := idx.StackMembers(ctx, "nope"); len(m) != 0 {
		t.Errorf("unknown stack: %v", m)
	}
	// By tag: one result per stack, and of the stack the picture with the tag.
	hits, _ := idx.WithTag(ctx, "beach", "")
	if len(hits) != 2 {
		t.Fatalf("WithTag = %+v", hits)
	}
	for _, h := range hits {
		if h.SHA256 == "two" {
			t.Errorf("the stack is shown by a picture without the tag")
		}
	}
}

func TestFingerprint(t *testing.T) {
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
	ramp := func(x, y int) color.Color { return color.Gray{uint8(255 - x)} }
	stripes := func(x, y int) color.Color { return color.Gray{uint8((x / 32 % 2) * 255)} }
	a, _ := Fingerprint(write("a.jpg", 256, 192, 90, ramp))
	b, _ := Fingerprint(write("b.jpg", 128, 96, 40, ramp)) // smaller and recompressed
	c, err := Fingerprint(write("c.jpg", 256, 192, 90, stripes))
	if err != nil {
		t.Fatal(err)
	}
	if d := bits.OnesCount64(a ^ b); d > stackHashBits {
		t.Errorf("the same picture resized differs in %d bits", d)
	}
	if d := bits.OnesCount64(a ^ c); d <= stackHashBits {
		t.Errorf("different pictures differ in only %d bits", d)
	}
	if _, err := Fingerprint(filepath.Join(dir, "missing.jpg")); err == nil {
		t.Error("missing file should fail")
	}
}
