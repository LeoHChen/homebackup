package search

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"image"
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LeoHChen/homebackup/internal/catalog"
	"github.com/LeoHChen/homebackup/internal/config"
	"github.com/LeoHChen/homebackup/internal/engine"
	"github.com/LeoHChen/homebackup/internal/source"
	"github.com/LeoHChen/homebackup/internal/sources/device"
	"github.com/LeoHChen/homebackup/internal/store"
	"github.com/LeoHChen/homebackup/internal/thumbs"
)

// fakeModels is an OpenAI-compatible server. It "sees" an image by its
// dominant color and embeds text as a bag of words, so related text is close.
type fakeModels struct {
	t            *testing.T
	describes    atomic.Int64
	rejectEffort bool
	down         atomic.Bool
	sawEffort    atomic.Int64
	// common is added to every embedding dimension, like the shared
	// component real caption embeddings have.
	common float32
}

var colorWords = map[string]string{
	"red":   `{"caption":"A red sunset over the beach.","tags":["Sunset","beach","sunset"," red "],"text":"","kind":"photo"}`,
	"green": `{"caption":"A dog runs across a green meadow.","tags":["dog","meadow","grass"],"text":"","kind":"photo"}`,
	"blue":  "```json\n{\"caption\":\"A receipt from a coffee shop.\",\"tags\":[\"receipt\",\"document\"],\"text\":\"TOTAL 4.50\",\"kind\":\"document\"}\n```",
}

func (f *fakeModels) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		if f.down.Load() {
			http.Error(w, "loading", http.StatusServiceUnavailable)
			return
		}
		var req struct {
			Effort   *string `json:"reasoning_effort"`
			Messages []struct {
				Content json.RawMessage `json:"content"`
			} `json:"messages"`
		}
		b, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(b, &req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if req.Effort != nil {
			f.sawEffort.Add(1)
			if f.rejectEffort {
				http.Error(w, `{"error":"unknown field reasoning_effort"}`, http.StatusBadRequest)
				return
			}
		}
		reply := ""
		var parts []struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			ImageURL struct {
				URL string `json:"url"`
			} `json:"image_url"`
		}
		if json.Unmarshal(req.Messages[0].Content, &parts) == nil && len(parts) > 0 {
			f.describes.Add(1)
			raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(parts[0].ImageURL.URL, "data:image/jpeg;base64,"))
			if err != nil {
				f.t.Errorf("image is not base64 JPEG: %v", err)
			}
			img, _, err := image.Decode(bytes.NewReader(raw))
			if err != nil {
				f.t.Errorf("image does not decode: %v", err)
				http.Error(w, "bad image", http.StatusBadRequest)
				return
			}
			r, g, b, _ := img.At(img.Bounds().Dx()/2, img.Bounds().Dy()/2).RGBA()
			switch {
			case r > g && r > b:
				reply = colorWords["red"]
			case g > b:
				reply = colorWords["green"]
			default:
				reply = colorWords["blue"]
			}
		} else {
			var text string
			_ = json.Unmarshal(req.Messages[0].Content, &text)
			if strings.Contains(text, "exactly one category") {
				// Knows a few tags, forgets "grass", and invents a category for "red".
				known := map[string]string{"beach": "places", "sunset": "nature", "dog": "animals", "meadow": "nature", "receipt": "documents", "document": "documents", "red": "colours"}
				items := []map[string]string{}
				for _, tag := range strings.Split(text[strings.LastIndex(text, "Tags:\n")+6:], "\n") {
					if c, ok := known[tag]; ok {
						items = append(items, map[string]string{"tag": tag, "category": c})
					}
				}
				b, _ := json.Marshal(map[string]any{"items": items})
				reply = string(b)
			} else if strings.Contains(text, "狗") {
				reply = `"dog"`
			} else {
				reply = "unknown"
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": reply}}}})
	})
	mux.HandleFunc("POST /v1/embeddings", func(w http.ResponseWriter, r *http.Request) {
		if f.down.Load() {
			http.Error(w, "loading", http.StatusServiceUnavailable)
			return
		}
		var req struct {
			Input []string `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		data := []any{}
		for i, in := range req.Input {
			if !strings.HasPrefix(in, "search_") {
				f.t.Errorf("nomic input without task prefix: %q", in)
			}
			v := bagOfWords(in)
			for j := range v {
				v[j] += f.common
			}
			data = append(data, map[string]any{"index": i, "embedding": v})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	})
	return mux
}

func bagOfWords(s string) []float32 {
	v := make([]float32, 64)
	for _, w := range keywords(strings.TrimPrefix(strings.TrimPrefix(s, "search_document: "), "search_query: ")) {
		h := fnv.New32a()
		h.Write([]byte(strings.TrimSuffix(w, "s")))
		v[h.Sum32()%64] += 1
	}
	v[0] += 0.01 // never the zero vector
	return v
}

type env struct {
	fake *fakeModels
	eng  *engine.Engine
	idx  *Index
	ix   *Indexer
	svc  *Service
}

func newEnv(t *testing.T) *env {
	t.Helper()
	fake := &fakeModels{t: t}
	ts := httptest.NewServer(fake.handler())
	t.Cleanup(ts.Close)
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cat, err := catalog.Open(filepath.Join(st.StateDir(), "catalog.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cat.Close() })
	eng := engine.New(st, cat, config.Default().Retention, nil)
	eng.Register(device.New("iphone"), "device-upload", 0)
	idx, err := OpenIndex(filepath.Join(st.StateDir(), "search.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { idx.Close() })
	llm := &Client{Endpoint: ts.URL, VisionModel: "vision", EmbedModel: "nomic-embed-text"}
	log := slog.New(slog.DiscardHandler)
	return &env{
		fake: fake, eng: eng, idx: idx,
		ix:  &Indexer{Index: idx, LLM: llm, Thumbs: thumbs.New(filepath.Join(st.StateDir(), "thumbs"), log), Engine: eng, Log: log, Workers: 2},
		svc: &Service{Index: idx, LLM: llm, Log: log},
	}
}

func pngOf(c color.Color, salt int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, 40+salt, 30))
	for y := range 30 {
		for x := range 40 + salt {
			img.Set(x, y, c)
		}
	}
	var b bytes.Buffer
	_ = png.Encode(&b, img)
	return b.Bytes()
}

func (e *env) put(t *testing.T, p string, data []byte) {
	t.Helper()
	err := e.eng.Put(context.Background(), "iphone", source.Item{SourceID: p, Path: p, Size: int64(len(data)), Modified: time.Now()}, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
}

var (
	red   = color.RGBA{220, 30, 30, 255}
	green = color.RGBA{30, 200, 30, 255}
	blue  = color.RGBA{30, 30, 220, 255}
)

func TestIndexAndSearch(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.put(t, "2026/11/sunset.png", pngOf(red, 0))
	e.put(t, "2026/11/dog.png", pngOf(green, 0))
	e.put(t, "2026/11/receipt.png", pngOf(blue, 0))
	e.put(t, "2026/11/dog copy.png", pngOf(green, 0)) // same content: described once
	e.put(t, "2026/11/notes.txt", []byte("not a picture"))
	e.put(t, ".cache/thumb.png", pngOf(red, 1))                                         // hidden folder
	e.put(t, "Photos Library.photoslibrary/resources/derivatives/x.png", pngOf(red, 2)) // app-internal copy
	e.put(t, "Photos Library.photoslibrary/originals/A/y.png", pngOf(green, 3))         // a real picture

	n, err := e.ix.Pass(ctx)
	if err != nil || n != 4 {
		t.Fatalf("Pass = %d, %v; want 4 described", n, err)
	}
	if got := e.fake.describes.Load(); got != 4 {
		t.Fatalf("model was asked %d times, want 4", got)
	}
	// Nothing new: the model is not asked again.
	if n, err := e.ix.Pass(ctx); err != nil || n != 0 || e.fake.describes.Load() != 4 {
		t.Fatalf("second Pass = %d, %v, %d describes", n, err, e.fake.describes.Load())
	}
	st, _ := e.idx.Stats(ctx)
	if st.Indexed != 4 || st.Failed != 0 {
		t.Fatalf("stats = %+v", st)
	}

	res, err := e.svc.Search(ctx, "photos of a sunset at the beach", 10)
	if err != nil || res.Mode != "semantic" || len(res.Hits) == 0 {
		t.Fatalf("search = %+v, %v", res, err)
	}
	if !strings.Contains(res.Hits[0].Caption, "sunset") {
		t.Errorf("top hit = %q, want the sunset", res.Hits[0].Caption)
	}
	// Tags are cleaned up: lower case, trimmed, no repeats.
	if got := strings.Join(res.Hits[0].Tags, ","); got != "sunset,beach,red" {
		t.Errorf("tags = %q", got)
	}
	for _, h := range res.Hits {
		if strings.Contains(h.Caption, "receipt") {
			t.Errorf("unrelated receipt is in the results for a sunset: %+v", res.Hits)
		}
	}

	// A fenced JSON reply is understood, and text in the image is searchable.
	res, err = e.svc.Search(ctx, "receipt", 10)
	if err != nil || len(res.Hits) == 0 || res.Hits[0].Text != "TOTAL 4.50" || res.Hits[0].Kind != "document" {
		t.Fatalf("receipt search = %+v, %v", res, err)
	}

	// Another language is translated first.
	res, err = e.svc.Search(ctx, "狗", 10)
	if err != nil || res.Translated != "dog" || len(res.Hits) == 0 || !strings.Contains(res.Hits[0].Caption, "dog") {
		t.Fatalf("translated search = %+v, %v", res, err)
	}

	if _, err := e.svc.Search(ctx, "   ", 10); !errors.Is(err, ErrEmptyQuery) {
		t.Errorf("empty query: %v", err)
	}
	tags, err := e.idx.TopTags(ctx, 3)
	if err != nil || len(tags) != 3 || tags[0].Tag != "dog" || tags[0].Count != 2 {
		t.Errorf("top tags = %+v, %v", tags, err)
	}
}

// With enough items the shared component of the embeddings is removed, so
// a query that matches nothing returns nothing instead of everything.
func TestCenteredRanking(t *testing.T) {
	e := newEnv(t)
	e.fake.common = 0.5
	ctx := context.Background()
	for i := range 20 {
		e.put(t, fmt.Sprintf("r%d.png", i), pngOf(red, i))
		e.put(t, fmt.Sprintf("g%d.png", i), pngOf(green, i))
		e.put(t, fmt.Sprintf("b%d.png", i), pngOf(blue, i))
	}
	if n, err := e.ix.Pass(ctx); err != nil || n != 60 {
		t.Fatalf("Pass = %d, %v", n, err)
	}
	if snap, _ := e.idx.snapshot(ctx); snap.mean == nil {
		t.Fatal("60 items should be centered")
	}
	res, err := e.svc.Search(ctx, "evening sky over the ocean beach", 100)
	if err != nil || len(res.Hits) != 20 {
		t.Fatalf("beach search: %d hits, %v", len(res.Hits), err)
	}
	for _, h := range res.Hits {
		if !strings.Contains(h.Caption, "beach") {
			t.Fatalf("unrelated hit %q", h.Caption)
		}
	}
	if res, _ := e.svc.Search(ctx, "airplane cockpit", 100); len(res.Hits) != 0 {
		t.Errorf("a query nothing matches returned %d hits (top %.2f)", len(res.Hits), res.Hits[0].Score)
	}
}

func TestOverviewAndCategories(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	for i := range 3 {
		e.put(t, fmt.Sprintf("r%d.png", i), pngOf(red, i))
	}
	for i := range 2 {
		e.put(t, fmt.Sprintf("g%d.png", i), pngOf(green, i))
		e.put(t, fmt.Sprintf("b%d.png", i), pngOf(blue, i))
	}
	if n, err := e.ix.Pass(ctx); err != nil || n != 7 {
		t.Fatalf("Pass = %d, %v", n, err)
	}
	ov, err := e.idx.Overview(ctx, 100)
	if err != nil || ov.Indexed != 7 {
		t.Fatalf("overview = %+v, %v", ov, err)
	}
	// Most common first; before sorting no tag has a category.
	if ov.Tags[0].Count != 3 || ov.Tags[0].Category != "" || len(ov.Tags[0].Covers) != 3 {
		t.Fatalf("first tag = %+v", ov.Tags[0])
	}
	covers := map[string]string{}
	for _, tg := range ov.Tags {
		covers[tg.Tag] = tg.Covers[0]
	}
	// Tags of the same three pictures get different covers.
	if covers["sunset"] == covers["beach"] || covers["beach"] == covers["red"] {
		t.Errorf("covers repeat: %v", covers)
	}
	if len(ov.Kinds) != 1 || ov.Kinds[0].Kind != "document" || ov.Kinds[0].Count != 2 {
		t.Errorf("kinds = %+v", ov.Kinds)
	}

	n, err := e.ix.Categorize(ctx)
	if err != nil || n != len(ov.Tags) {
		t.Fatalf("Categorize = %d, %v; want %d", n, err, len(ov.Tags))
	}
	cats, _ := e.idx.TagCategories(ctx)
	for tag, want := range map[string]string{"beach": "places", "dog": "animals", "receipt": "documents",
		"grass": "other", // the model left it out
		"red":   "other", // the model made a category up
	} {
		if cats[tag] != want {
			t.Errorf("category of %q = %q, want %q", tag, cats[tag], want)
		}
	}
	// Everything has an answer now, so the model is not asked again.
	if n, err := e.ix.Categorize(ctx); err != nil || n != 0 {
		t.Errorf("second Categorize = %d, %v", n, err)
	}

	hits, err := e.idx.WithTag(ctx, " Dog ", "")
	if err != nil || len(hits) != 2 {
		t.Errorf("WithTag(dog) = %d hits, %v", len(hits), err)
	}
	if hits, _ := e.idx.WithTag(ctx, "", "document"); len(hits) != 2 {
		t.Errorf("WithTag(kind document) = %d hits", len(hits))
	}
	// Singular and plural are one tag.
	if hits, _ := e.idx.WithTag(ctx, "dogs", ""); len(hits) != 2 {
		t.Errorf("WithTag(dogs) = %d hits, want the 2 tagged dog", len(hits))
	}
	if c := canonicalTags([]doc{{labels: Labels{Tags: []string{"mountains", "glass"}}}, {labels: Labels{Tags: []string{"mountains", "mountain", "glasses"}}}, {labels: Labels{Tags: []string{"glass", "bus"}}}}); c["mountain"] != "mountains" || len(c) != 1 { // glass and glasses are different things
		t.Errorf("canonicalTags = %v", c)
	}
	if hits, _ := e.idx.WithTag(ctx, "do", ""); len(hits) != 0 {
		t.Errorf("a tag matches whole, not by prefix: %d hits", len(hits))
	}
}

func TestKeywordFallbackWhenModelsAreDown(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.put(t, "a.png", pngOf(red, 0))
	e.put(t, "b.png", pngOf(green, 0))
	if n, err := e.ix.Pass(ctx); err != nil || n != 2 {
		t.Fatalf("Pass = %d, %v", n, err)
	}
	e.fake.down.Store(true)
	res, err := e.svc.Search(ctx, "dogs", 10)
	if err != nil || res.Mode != "keyword" || len(res.Hits) != 1 || !strings.Contains(res.Hits[0].Caption, "dog") {
		t.Fatalf("keyword search = %+v, %v", res, err)
	}
	if res, _ := e.svc.Search(ctx, "airplane", 10); len(res.Hits) != 0 {
		t.Errorf("no keyword matches expected, got %+v", res.Hits)
	}

	// New files wait while the server is down, and are picked up afterwards.
	e.put(t, "c.png", pngOf(blue, 0))
	if n, err := e.ix.Pass(ctx); !errors.Is(err, ErrUnavailable) || n != 0 {
		t.Fatalf("Pass while down = %d, %v; want ErrUnavailable", n, err)
	}
	if p := e.ix.Progress(); p.LastError == "" || p.Running {
		t.Errorf("progress = %+v", p)
	}
	if st, _ := e.idx.Stats(ctx); st.Failed != 0 {
		t.Errorf("an outage must not count against the file: %+v", st)
	}
	e.fake.down.Store(false)
	if n, err := e.ix.Pass(ctx); err != nil || n != 1 {
		t.Fatalf("Pass after recovery = %d, %v", n, err)
	}
}

func TestLivePhotoVideoIsSkipped(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.put(t, "DCIM/IMG_0001.PNG", pngOf(red, 0))
	e.put(t, "DCIM/IMG_0001.MOV", []byte("the moving half of the live photo"))
	todo, _, _, err := e.ix.scan(ctx)
	if err != nil || len(todo) != 1 || todo[0].Path != "DCIM/IMG_0001.PNG" {
		t.Fatalf("scan = %+v, %v", todo, err)
	}
	// A video on its own is described.
	e.put(t, "DCIM/IMG_0002.MOV", []byte("a clip of its own"))
	if todo, _, _, _ := e.ix.scan(ctx); len(todo) != 2 {
		t.Fatalf("scan with a lone video = %+v", todo)
	}
}

func TestUndecodableFileIsNotRetriedForever(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.put(t, "ok.png", pngOf(red, 0))
	e.put(t, "broken.png", []byte("not really a picture"))
	if _, err := e.ix.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if st, _ := e.idx.Stats(ctx); st.Indexed != 1 || st.Failed != 1 {
		t.Fatalf("stats = %+v, want 1 described and 1 failed", st)
	}
	if n, err := e.ix.Pass(ctx); err != nil || n != 0 {
		t.Fatalf("an undecodable file is not retried forever: %d, %v", n, err)
	}
}

func TestServerWithoutReasoningEffort(t *testing.T) {
	e := newEnv(t)
	e.fake.rejectEffort = true
	e.put(t, "a.png", pngOf(red, 0))
	e.put(t, "b.png", pngOf(green, 0))
	e.ix.Workers = 1
	if n, err := e.ix.Pass(context.Background()); err != nil || n != 2 {
		t.Fatalf("Pass = %d, %v", n, err)
	}
	if got := e.fake.sawEffort.Load(); got != 1 {
		t.Errorf("reasoning_effort was sent %d times, want once before giving it up", got)
	}
}

func TestCutOffReplyKeepsCaptionAndTags(t *testing.T) {
	l, err := parseLabels(`{"caption": "A printed medical report.", "tags": ["document", "Report"], "text": "Patient name: ... and it goes on until the token limit cuts`)
	if err != nil || l.Caption != "A printed medical report." || strings.Join(l.Tags, ",") != "document,report" || l.Text != "" {
		t.Fatalf("labels = %+v, %v", l, err)
	}
	// Cut off inside the tags: the tags decoded so far are dropped, the caption stays.
	if l, err := parseLabels(`{"caption": "A cat.", "tags": ["cat", "sof`); err != nil || l.Caption != "A cat." {
		t.Fatalf("labels = %+v, %v", l, err)
	}
	for _, bad := range []string{"", "no json here", `{"caption": "cut off in the cap`} {
		if _, err := parseLabels(bad); err == nil {
			t.Errorf("parseLabels(%q) should fail", bad)
		}
	}
}

func TestContainsWord(t *testing.T) {
	text := "a dog runs on the beach\ncats\nbirthday cake"
	for w, want := range map[string]bool{"dog": true, "dogs": true, "cat": true, "do": false, "each": false, "cake": true, "birth": false} {
		if got := containsWord(text, w); got != want {
			t.Errorf("containsWord(%q) = %v, want %v", w, got, want)
		}
	}
	if !containsWord("海边的日落", "日落") {
		t.Error("CJK words match anywhere")
	}
}

func TestSkipPath(t *testing.T) {
	for p, want := range map[string]bool{
		"2026/11/IMG_1.HEIC":                               false,
		".trash/IMG_1.HEIC":                                true,
		"backup/.isync/x.jpg":                              true,
		"Photos Library.photoslibrary/resources/a/b.jpeg":  true,
		"Photos Library.photoslibrary/originals/0/a.heic":  false,
		"old/iPhoto.photoslibrary/Masters/2012/a.jpg":      false,
		"Photos Library.photoslibrary":                     false,
		"pics/my.photoslibrary/scopes/syndication/x/a.jpg": true,
	} {
		if got := skipPath(p); got != want {
			t.Errorf("skipPath(%q) = %v, want %v", p, got, want)
		}
	}
}
