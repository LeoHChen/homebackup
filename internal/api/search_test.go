package api

import (
	"context"
	"encoding/json"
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
	"github.com/LeoHChen/homebackup/internal/search"
	"github.com/LeoHChen/homebackup/internal/sources/device"
	"github.com/LeoHChen/homebackup/internal/store"
)

// searchEnv is a server with a search index filled by hand. The model
// server is unreachable, so queries are matched by keyword.
func newSearchEnv(t *testing.T) (*devEnv, *search.Index) {
	t.Helper()
	s, idx := newSearchServer(t)
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return &devEnv{ts: ts, eng: s.Engine}, idx
}

func newSearchServer(t *testing.T) (*Server, *search.Index) {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cat, err := catalog.Open(filepath.Join(st.StateDir(), "catalog.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cat.Close() })
	idx, err := search.OpenIndex(filepath.Join(st.StateDir(), "search.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { idx.Close() })
	eng := engine.New(st, cat, config.Default().Retention, nil)
	eng.Register(device.New("iphone"), "device-upload", 0)
	eng.Register(device.New("files"), engine.WritableType, 0)
	photos := &Search{Service: &search.Service{Index: idx, Engine: eng, Log: slog.New(slog.DiscardHandler),
		LLM: &search.Client{Endpoint: "http://127.0.0.1:0", VisionModel: "v", EmbedModel: "e", HTTP: &http.Client{Timeout: time.Second}}}}
	s := &Server{Version: "test", Engine: eng, Status: func() Status { return Status{} },
		Tokens: Authenticators{&DeviceTokens{Catalog: cat}, StaticTokens{"admin"}},
		Search: func() *Search { return photos }}
	return s, idx
}

func TestSearchEndpoint(t *testing.T) {
	e, idx := newSearchEnv(t)
	ctx := context.Background()
	_, body := e.upload(t, "admin", map[string]any{"source": "iphone", "itemId": "a1", "path": "2026/11/IMG_1.JPG"}, []byte("beach picture bytes"))
	beach := decode[FileJSON](t, body)
	e.upload(t, "admin", map[string]any{"source": "files", "path": "copies/IMG_1 copy.JPG"}, []byte("beach picture bytes"))
	_, body = e.upload(t, "admin", map[string]any{"source": "iphone", "itemId": "a2", "path": "2026/11/IMG_2.JPG"}, []byte("cake picture bytes"))
	cake := decode[FileJSON](t, body)
	if beach.SHA256 == "" || cake.SHA256 == "" {
		t.Fatalf("uploads: %+v %+v", beach, cake)
	}
	put := func(sha, caption string, tags ...string) {
		if err := idx.Put(ctx, search.Entry{SHA256: sha, Labels: search.Labels{Caption: caption, Tags: tags, Kind: "photo"}, IndexedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	put(beach.SHA256, "Two children build a sandcastle on a beach.", "beach", "children", "sand")
	put(cake.SHA256, "A birthday cake with candles.", "cake", "birthday")
	put(strings.Repeat("0", 64), "A beach nobody has a file for anymore.", "beach")

	if resp, _ := e.req(t, "GET", "/api/v1/search?q=beach", "", nil, nil); resp.StatusCode != 401 {
		t.Fatalf("unauthenticated = %d", resp.StatusCode)
	}
	resp, b := e.req(t, "GET", "/api/v1/search?q=kids+at+the+beach", "admin", nil, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("search = %d %s", resp.StatusCode, b)
	}
	var out struct {
		Mode  string           `json:"mode"`
		Items []SearchItemJSON `json:"items"`
	}
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	// One result for the two copies; the hit without a file is left out.
	if out.Mode != "keyword" || len(out.Items) != 1 {
		t.Fatalf("search = %s", b)
	}
	it := out.Items[0]
	if it.File.SHA256 != beach.SHA256 || it.Copies != 2 || it.Caption == "" || len(it.Tags) != 3 || it.File.Media != "photo" {
		t.Errorf("item = %+v", it)
	}
	// Limited to one source, only that copy counts.
	_, b = e.req(t, "GET", "/api/v1/search?q=beach&source=iphone", "admin", nil, nil)
	if err := json.Unmarshal(b, &out); err != nil || len(out.Items) != 1 || out.Items[0].Copies != 1 || out.Items[0].File.Source != "iphone" {
		t.Errorf("source filter = %s", b)
	}
	for _, bad := range []string{"/api/v1/search", "/api/v1/search?q=+", "/api/v1/search?q=x&limit=0"} {
		if resp, _ := e.req(t, "GET", bad, "admin", nil, nil); resp.StatusCode != 400 {
			t.Errorf("%s = %d, want 400", bad, resp.StatusCode)
		}
	}

	resp, b = e.req(t, "GET", "/api/v1/files/"+cake.ID+"/labels", "admin", nil, nil)
	if l := decode[LabelsJSON](t, b); resp.StatusCode != 200 || l.Caption != "A birthday cake with candles." || len(l.Tags) != 2 {
		t.Errorf("labels = %d %s", resp.StatusCode, b)
	}
	_, body = e.upload(t, "admin", map[string]any{"source": "iphone", "itemId": "a3", "path": "2026/11/IMG_3.JPG"}, []byte("not described yet"))
	if resp, _ := e.req(t, "GET", "/api/v1/files/"+decode[FileJSON](t, body).ID+"/labels", "admin", nil, nil); resp.StatusCode != 404 {
		t.Errorf("labels of an undescribed file = %d, want 404", resp.StatusCode)
	}

	// Browse by tag: exact tag, newest path first, paged.
	_, body = e.upload(t, "admin", map[string]any{"source": "iphone", "itemId": "a4", "path": "2026/12/IMG_4.JPG"}, []byte("another beach"))
	put(decode[FileJSON](t, body).SHA256, "A dog on a beach.", "beach", "dog")
	var page struct {
		Total int              `json:"total"`
		Items []SearchItemJSON `json:"items"`
	}
	_, b = e.req(t, "GET", "/api/v1/search?tag=beach&limit=1", "admin", nil, nil)
	if err := json.Unmarshal(b, &page); err != nil || page.Total != 2 || len(page.Items) != 1 || page.Items[0].File.Path != "2026/12/IMG_4.JPG" {
		t.Errorf("tag page 1 = %s", b)
	}
	_, b = e.req(t, "GET", "/api/v1/search?tag=beach&limit=1&offset=1&source=iphone", "admin", nil, nil)
	if err := json.Unmarshal(b, &page); err != nil || page.Total != 2 || len(page.Items) != 1 || page.Items[0].File.Path != "2026/11/IMG_1.JPG" {
		t.Errorf("tag page 2 = %s", b)
	}
	if resp, _ := e.req(t, "GET", "/api/v1/search?tag=beach&offset=-1", "admin", nil, nil); resp.StatusCode != 400 {
		t.Errorf("negative offset = %d", resp.StatusCode)
	}

	// Explore: the cloud has every tag; groups hold sorted tags that are common enough.
	if err := idx.SetTagCategories(ctx, map[string]string{"beach": "places", "dog": "animals", "sand": "other"}); err != nil {
		t.Fatal(err)
	}
	resp, b = e.req(t, "GET", "/api/v1/search/explore", "admin", nil, nil)
	var ex struct {
		Indexed int                `json:"indexed"`
		Words   []search.TagCount  `json:"words"`
		Groups  []ExploreGroupJSON `json:"groups"`
	}
	if err := json.Unmarshal(b, &ex); err != nil || resp.StatusCode != 200 {
		t.Fatalf("explore = %d %s", resp.StatusCode, b)
	}
	if ex.Indexed != 4 || len(ex.Words) != 6 || ex.Words[0].Tag != "beach" || ex.Words[0].Count != 3 {
		t.Errorf("explore words = %+v", ex.Words)
	}
	// "beach" is on 3 items (one has no file left); "dog" is on 1, too few for a tile.
	if len(ex.Groups) != 1 || ex.Groups[0].Category != "places" || len(ex.Groups[0].Tags) != 1 || ex.Groups[0].Tags[0].Cover == nil {
		t.Errorf("explore groups = %s", b)
	}

	// Stacks: two pictures taken seconds apart that are the same frame show as one.
	taken := time.Date(2026, 7, 1, 15, 0, 0, 0, time.UTC)
	// Both get the same look: the same frame taken twice.
	sameFrame := make([]byte, 16*16+8*8*3)
	for i := range sameFrame[:256] {
		sameFrame[i] = byte(i % 100)
	}
	stack := func(path, item string, at time.Time, size int64) FileJSON {
		_, body := e.upload(t, "admin", map[string]any{"source": "iphone", "itemId": item, "path": path}, []byte(path))
		f := decode[FileJSON](t, body)
		if err := idx.Put(ctx, search.Entry{SHA256: f.SHA256, Labels: search.Labels{Caption: "Hikers on a ridge.", Tags: []string{"hiking"}},
			IndexedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		if err := idx.SetMeta(ctx, f.SHA256, search.Meta{Taken: at, Look: sameFrame, Bytes: size}); err != nil {
			t.Fatal(err)
		}
		return f
	}
	s1 := stack("2026/07/IMG_10.JPG", "s1", taken, 100)
	s2 := stack("2026/07/IMG_11.JPG", "s2", taken.Add(3*time.Second), 900)
	_, b = e.req(t, "GET", "/api/v1/search?tag=hiking", "admin", nil, nil)
	if err := json.Unmarshal(b, &page); err != nil || page.Total != 1 || page.Items[0].Stack == nil || page.Items[0].Stack.Count != 2 ||
		page.Items[0].File.ID != s2.ID || page.Items[0].Taken != "2026-07-01T15:00:03" {
		t.Fatalf("tag page with a stack = %s", b)
	}
	resp, b = e.req(t, "GET", "/api/v1/stacks/"+page.Items[0].Stack.ID, "admin", nil, nil)
	var members struct {
		Items []SearchItemJSON `json:"items"`
	}
	if err := json.Unmarshal(b, &members); err != nil || resp.StatusCode != 200 || len(members.Items) != 2 ||
		members.Items[0].File.ID != s1.ID || members.Items[1].Stack == nil || !members.Items[1].Stack.Cover {
		t.Fatalf("stack members = %d %s", resp.StatusCode, b)
	}
	if resp, _ := e.req(t, "GET", "/api/v1/stacks/gone", "admin", nil, nil); resp.StatusCode != 404 {
		t.Errorf("unknown stack = %d", resp.StatusCode)
	}
	// Rejecting one member keeps it out of this query, including expanded stacks.
	stackPath := "/api/v1/stacks/" + page.Items[0].Stack.ID
	resp, b = e.req(t, "PUT", "/api/v1/search/feedback/"+s2.ID, "admin", strings.NewReader(`{"query":"ridge","rating":"bad"}`), nil)
	if resp.StatusCode != 204 {
		t.Fatalf("rate stack: %d %s", resp.StatusCode, b)
	}
	_, b = e.req(t, "GET", "/api/v1/search?q=ridge&plain=1", "admin", nil, nil)
	visible := decode[struct {
		Total int
		Items []SearchItemJSON
	}](t, b)
	if visible.Total != 1 || len(visible.Items) != 1 || visible.Items[0].File.ID != s1.ID || visible.Items[0].Stack != nil {
		t.Fatalf("remaining stack representative: %s", b)
	}
	_, b = e.req(t, "GET", stackPath+"?q=ridge", "admin", nil, nil)
	if items := decode[struct{ Items []SearchItemJSON }](t, b).Items; len(items) != 1 || items[0].File.ID != s1.ID {
		t.Fatalf("query stack: %s", b)
	}
	_, b = e.req(t, "GET", stackPath, "admin", nil, nil)
	if len(decode[struct{ Items []SearchItemJSON }](t, b).Items) != 2 {
		t.Fatalf("library stack: %s", b)
	}
	// The folder listing marks both, and which one to show.
	_, b = e.req(t, "GET", "/api/v1/files?source=iphone&path=2026/07", "admin", nil, nil)
	var listing struct {
		Items []FileJSON `json:"items"`
	}
	if err := json.Unmarshal(b, &listing); err != nil || len(listing.Items) != 2 || listing.Items[0].Stack == nil ||
		listing.Items[0].Stack.Cover || !listing.Items[1].Stack.Cover || listing.Items[0].Stack.ID != listing.Items[1].Stack.ID {
		t.Fatalf("listing = %s", b)
	}

	// The video half of a Live Photo is not a result of its own.
	for _, name := range []string{"2026/08/IMG_20.HEIC", "2026/08/IMG_20.MOV", "2026/08/IMG_21.MOV"} {
		_, body := e.upload(t, "admin", map[string]any{"source": "iphone", "itemId": name, "path": name}, []byte(name))
		put(decode[FileJSON](t, body).SHA256, "A fountain.", "fountain")
	}
	_, b = e.req(t, "GET", "/api/v1/search?tag=fountain", "admin", nil, nil)
	if err := json.Unmarshal(b, &page); err != nil || page.Total != 2 || page.Items[0].File.Name != "IMG_21.MOV" || page.Items[1].File.Name != "IMG_20.HEIC" {
		t.Errorf("live photo halves in tag results: %s", b)
	}
	_, b = e.req(t, "GET", "/api/v1/search?q=fountain", "admin", nil, nil)
	if n := strings.Count(string(b), `"caption"`); n != 2 {
		t.Errorf("search shows %d fountain results, want 2: %s", n, b)
	}

	resp, b = e.req(t, "GET", "/api/v1/search/status", "admin", nil, nil)
	st := decode[map[string]any](t, b)
	if resp.StatusCode != 200 || st["enabled"] != true || st["indexed"] != float64(9) || len(st["topTags"].([]any)) == 0 {
		t.Errorf("status = %s", b)
	}
}

func TestSearchNotSetUp(t *testing.T) {
	e := newDevEnv(t)
	resp, b := e.req(t, "GET", "/api/v1/search/status", "admin", nil, nil)
	if resp.StatusCode != 200 || decode[map[string]any](t, b)["enabled"] != false {
		t.Fatalf("status = %d %s", resp.StatusCode, b)
	}
	if resp, _ := e.req(t, "GET", "/api/v1/search?q=beach", "admin", nil, nil); resp.StatusCode != 404 {
		t.Fatalf("search without setup = %d, want 404", resp.StatusCode)
	}
	if resp, _ := e.req(t, "GET", "/api/v1/search/explore", "admin", nil, nil); resp.StatusCode != 404 {
		t.Fatalf("explore without setup = %d, want 404", resp.StatusCode)
	}
}

func TestPhotoIndexLoading(t *testing.T) {
	s, _ := newSearchServer(t)
	ready := s.Search()
	var photos atomic.Pointer[Search]
	s.Search = photos.Load
	h := s.Handler()
	get := func(path, token string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/v1"+path, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}

	for _, path := range []string{"/health", "/status", "/files?source=iphone"} {
		if w := get(path, "admin"); w.Code != http.StatusOK {
			t.Errorf("%s while loading = %d %s", path, w.Code, w.Body)
		}
	}
	for _, path := range []string{"/search?q=beach", "/search/status", "/timeline", "/places", "/map", "/people", "/summary"} {
		w := get(path, "admin")
		if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") == "" || !strings.Contains(w.Body.String(), `"code":"busy"`) {
			t.Errorf("%s while loading = %d %s", path, w.Code, w.Body)
		}
	}
	if w := get("/timeline", ""); w.Code != http.StatusUnauthorized {
		t.Errorf("unauthenticated timeline while loading = %d", w.Code)
	}

	photos.Store(ready)
	for _, path := range []string{"/search/status", "/timeline", "/places", "/people", "/summary"} {
		if w := get(path, "admin"); w.Code != http.StatusOK {
			t.Errorf("%s after loading = %d %s", path, w.Code, w.Body)
		}
	}
}

func TestSearchModelUsage(t *testing.T) {
	server, idx := newSearchServer(t)
	server.photoSearch().Service.LLM.UsageIndex = idx
	ts := httptest.NewServer(server.Handler())
	defer ts.Close()
	e := &devEnv{ts: ts, eng: server.Engine}
	const path = "/api/v1/search/usage"
	if r, _ := e.req(t, "GET", path, "", nil, nil); r.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous model usage: %d", r.StatusCode)
	}
	for _, tc := range []struct {
		q     string
		calls int
	}{{"2025", 0}, {"bicycle", 1}} {
		r, b := e.req(t, "GET", "/api/v1/search?plain=1&q="+tc.q, "admin", nil, nil)
		trace := decode[struct{ ModelCalls []search.ModelCall }](t, b)
		if r.StatusCode != http.StatusOK || trace.ModelCalls == nil || len(trace.ModelCalls) != tc.calls {
			t.Fatalf("trace for %s: %s", tc.q, b)
		}
	}
	r, b := e.req(t, "GET", path, "admin", nil, nil)
	report := decode[search.UsageReport](t, b)
	if r.StatusCode != http.StatusOK || r.Header.Get("Cache-Control") != "no-store" || len(report.Recent) != 1 || len(report.Totals) != 1 || report.Totals[0].Failed != 1 || report.Totals[0].Estimated != 0 {
		t.Fatalf("model usage: %s", b)
	}
}
