package search

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakePictures is a picture model service. It sees a picture by the colour in
// its middle and reads a request by its colour words, so "crimson" is close
// to a red picture whatever its caption says.
type fakePictures struct {
	t      *testing.T
	down   atomic.Bool
	embeds atomic.Int64
	texts  atomic.Int64
	model  atomic.Value // its name; "pictures-test" until set
}

func (f *fakePictures) name() string {
	if m, ok := f.model.Load().(string); ok {
		return m
	}
	return "pictures-test"
}

const pictureTestDim = 8

func pictureTestVec(dim int) []float32 {
	v := make([]float32, pictureTestDim)
	v[dim] = 1
	v[6] = 0.8 // a part every picture and request shares, as with real models
	return v
}

func encodePictureVec(v []float32) string { return base64.StdEncoding.EncodeToString(encodeVec(v)) }

func (f *fakePictures) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		if f.down.Load() {
			http.Error(w, "starting", http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "model": f.name()})
	})
	mux.HandleFunc("POST /embed", func(w http.ResponseWriter, r *http.Request) {
		if f.down.Load() {
			http.Error(w, "starting", http.StatusServiceUnavailable)
			return
		}
		f.embeds.Add(1)
		b, _ := io.ReadAll(r.Body)
		img, _, err := image.Decode(bytes.NewReader(b))
		if err != nil {
			http.Error(w, "not a picture", http.StatusBadRequest)
			return
		}
		cr, cg, cb, _ := img.At(img.Bounds().Dx()/2, img.Bounds().Dy()/2).RGBA()
		dim := 2 // blue
		switch {
		case cr > cg && cr > cb:
			dim = 0
		case cg > cr && cg > cb:
			dim = 1
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"model": f.name(), "emb": encodePictureVec(pictureTestVec(dim))})
	})
	mux.HandleFunc("POST /text", func(w http.ResponseWriter, r *http.Request) {
		if f.down.Load() {
			http.Error(w, "starting", http.StatusServiceUnavailable)
			return
		}
		f.texts.Add(1)
		var req struct {
			Texts []string `json:"texts"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		embs := make([]string, len(req.Texts))
		for i, t := range req.Texts {
			dim := 7 // nothing it can see
			switch t = strings.ToLower(t); {
			case strings.Contains(t, "crimson") || strings.Contains(t, "red"):
				dim = 0
			case strings.Contains(t, "emerald") || strings.Contains(t, "green"):
				dim = 1
			case strings.Contains(t, "navy") || strings.Contains(t, "blue"):
				dim = 2
			}
			embs[i] = encodePictureVec(pictureTestVec(dim))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"model": f.name(), "embs": embs})
	})
	return mux
}

// withPictures gives the environment a picture service.
func (e *env) withPictures(t *testing.T) *fakePictures {
	t.Helper()
	fp := &fakePictures{t: t}
	ts := httptest.NewServer(fp.handler())
	t.Cleanup(ts.Close)
	pc := NewPictureClient(ts.URL)
	e.ix.Pictures, e.svc.Pictures, e.ix.Service = pc, pc, e.svc
	return fp
}

func TestPictureSearch(t *testing.T) {
	e := newEnv(t)
	e.fake.common = 0.5
	fp := e.withPictures(t)
	ctx := context.Background()
	for i := range 20 {
		e.put(t, fmt.Sprintf("r%d.png", i), pngOf(red, i))
		e.put(t, fmt.Sprintf("g%d.png", i), pngOf(green, i))
		e.put(t, fmt.Sprintf("b%d.png", i), pngOf(blue, i))
	}
	if n, err := e.ix.Pass(ctx); err != nil || n != 60 {
		t.Fatalf("Pass = %d, %v", n, err)
	}

	// Before the picture model has looked, "crimson" is in no caption.
	if res := mustSearch(t, e, "crimson"); len(res.Hits) != 0 {
		t.Fatalf("crimson before the pictures were looked at: %d hits", len(res.Hits))
	}

	sent, left, err := e.ix.EmbedPictures(ctx)
	if err != nil || sent != 60 || left != 0 || e.ix.PicturesLeft() != 0 {
		t.Fatalf("EmbedPictures = %d, %d, %v (left %d)", sent, left, err, e.ix.PicturesLeft())
	}
	if sent, _, err := e.ix.EmbedPictures(ctx); err != nil || sent != 0 || fp.embeds.Load() != 60 {
		t.Fatalf("second EmbedPictures sent %d (%d in all), %v", sent, fp.embeds.Load(), err)
	}
	if snap, _ := e.idx.snapshot(ctx); snap.pmean == nil {
		t.Fatal("60 pictures should be centered")
	}

	// Now the red pictures are found by how they look.
	res, err := e.svc.Search(ctx, "crimson", Options{Limit: 100})
	if err != nil || len(res.Hits) != 20 {
		t.Fatalf("crimson: %d hits, %v", len(res.Hits), err)
	}
	for _, h := range res.Hits {
		if !strings.Contains(h.Caption, "sunset") {
			t.Fatalf("crimson found %q", h.Caption)
		}
	}
	// The captions still count: the sunsets are found by theirs as before.
	if res := mustSearch(t, e, "sunset at the beach"); len(res.Hits) == 0 || !strings.Contains(res.Hits[0].Caption, "sunset") {
		t.Fatalf("sunset search = %+v", res.Hits)
	}

	// With the picture service away, a search answers with the captions alone.
	fp.down.Store(true)
	if res := mustSearch(t, e, "sunset at the beach"); res.Mode != "semantic" || len(res.Hits) == 0 || !strings.Contains(res.Hits[0].Caption, "sunset") {
		t.Fatalf("sunset search with the picture service away = %+v", res)
	}
	if res := mustSearch(t, e, "crimson"); len(res.Hits) != 0 {
		t.Errorf("crimson with the picture service away: %d hits", len(res.Hits))
	}
}

func TestPicturesWaitForTheService(t *testing.T) {
	e := newEnv(t)
	fp := e.withPictures(t)
	fp.down.Store(true)
	ctx := context.Background()
	e.put(t, "a.png", pngOf(red, 0))
	e.put(t, "b.png", pngOf(green, 0))
	if _, err := e.ix.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	sent, left, err := e.ix.EmbedPictures(ctx)
	if !errors.Is(err, ErrUnavailable) || sent != 0 || left != 2 || e.ix.PicturesLeft() != 2 {
		t.Fatalf("EmbedPictures with the service away = %d, %d, %v", sent, left, err)
	}
	fp.down.Store(false)
	if sent, left, err := e.ix.EmbedPictures(ctx); err != nil || sent != 2 || left != 0 {
		t.Fatalf("EmbedPictures once it is back = %d, %d, %v", sent, left, err)
	}
	// Too few pictures to center: they take no part in ranking yet.
	if snap, _ := e.idx.snapshot(ctx); snap.pmean != nil {
		t.Error("two pictures should not be centered")
	}
	mustSearch(t, e, "crimson")
	if n := fp.texts.Load(); n != 0 {
		t.Errorf("with two pictures the picture model was asked %d times", n)
	}
	// Another model: its numbers do not compare with the old ones, so every
	// picture is looked at again. While the service is away it cannot tell,
	// and the pictures already seen count as done.
	fp.model.Store("pictures-test-2")
	fp.down.Store(true)
	if sent, left, err := e.ix.EmbedPictures(ctx); err != nil || sent != 0 || left != 0 {
		t.Fatalf("EmbedPictures with the service away = %d, %d, %v", sent, left, err)
	}
	fp.down.Store(false)
	if sent, left, err := e.ix.EmbedPictures(ctx); err != nil || sent != 2 || left != 0 {
		t.Fatalf("EmbedPictures with a new model = %d, %d, %v", sent, left, err)
	}
	if done, _ := e.idx.picturesDone(ctx); len(done) != 2 || done[e.allSHA(t)[0]] != "pictures-test-2" {
		t.Errorf("after the new model: %v", done)
	}
}

// The picture service does not wait for a pass to end: while the model
// server takes its time over a new file, the pictures already described are
// sent.
func TestPicturesDoNotWaitForThePass(t *testing.T) {
	e := newEnv(t)
	fp := e.withPictures(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e.put(t, "a.png", pngOf(red, 0))
	e.put(t, "b.png", pngOf(green, 0))
	if _, err := e.ix.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	hold := make(chan struct{})
	defer close(hold)
	e.fake.hold.Store(hold)
	e.put(t, "c.png", pngOf(blue, 0))

	stopped := make(chan struct{})
	go func() {
		e.ix.Run(ctx)
		close(stopped)
	}()
	deadline := time.Now().Add(10 * time.Second)
	for e.fake.held.Load() == 0 || fp.embeds.Load() < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("while a pass waits on the model server: %d requests held, %d pictures sent", e.fake.held.Load(), fp.embeds.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !e.ix.Progress().Running {
		t.Error("the pass should still be describing")
	}
	cancel()
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not stop")
	}
	// c.png is not described yet, so it is not sent either.
	if done, _ := e.idx.picturesDone(context.Background()); len(done) != 2 {
		t.Errorf("%d pictures done, want 2", len(done))
	}
}

func TestPictureClientRejectsBadAnswers(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/embed":
			_, _ = w.Write([]byte(`{"model":"m","emb":"not base64!"}`))
		case "/text":
			_ = json.NewEncoder(w).Encode(map[string]any{"model": "m", "embs": []string{encodePictureVec(pictureTestVec(0))}})
		default:
			http.Error(w, "broken", http.StatusInternalServerError)
		}
	}))
	defer ts.Close()
	c := NewPictureClient(ts.URL)
	ctx := context.Background()
	if _, _, err := c.Embed(ctx, []byte("x")); err == nil || errors.Is(err, ErrUnavailable) {
		t.Errorf("bad numbers: %v", err)
	}
	if _, _, err := c.EmbedTexts(ctx, []string{"a", "b"}); err == nil {
		t.Error("one answer for two texts was accepted")
	}
	if _, err := NewPictureClient("http://127.0.0.1:1").Health(ctx); !errors.Is(err, ErrUnavailable) {
		t.Errorf("nothing listening: %v", err)
	}
}

// allSHA returns the content hashes of the described pictures.
func (e *env) allSHA(t *testing.T) []string {
	t.Helper()
	snap, err := e.idx.snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, 0, len(snap.docs))
	for _, d := range snap.docs {
		out = append(out, d.sha)
	}
	return out
}
