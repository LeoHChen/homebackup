package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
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
	dead := httptest.NewServer(http.NotFoundHandler())
	dead.Close()
	s := &Server{Version: "test", Engine: eng, Status: func() Status { return Status{} },
		Tokens: StaticTokens{"admin"},
		Search: &Search{Service: &search.Service{Index: idx, Log: slog.New(slog.DiscardHandler),
			LLM: &search.Client{Endpoint: dead.URL, VisionModel: "v", EmbedModel: "e", HTTP: &http.Client{Timeout: time.Second}}}}}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return &devEnv{ts: ts, eng: eng}, idx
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

	resp, b = e.req(t, "GET", "/api/v1/search/status", "admin", nil, nil)
	st := decode[map[string]any](t, b)
	if resp.StatusCode != 200 || st["enabled"] != true || st["indexed"] != float64(3) || len(st["topTags"].([]any)) == 0 {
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
}
