package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/LeoHChen/homebackup/internal/catalog"
	"github.com/LeoHChen/homebackup/internal/search"
)

func TestPublishedTimelineDuringIndexChanges(t *testing.T) {
	s, idx := newSearchServer(t)
	ctx := context.Background()
	f, err := s.Engine.Catalog.PutFile(ctx, catalog.File{Source: "iphone", SourceItemID: "one", Path: "photo.jpg", SHA256: strings.Repeat("1", 64), Modified: time.Now()}, "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := idx.SetMeta(ctx, f.SHA256, search.Meta{HasGPS: true, Lat: 35, Lon: 135}); err != nil {
		t.Fatal(err)
	}
	if _, err := idx.People(ctx); err != nil {
		t.Fatal(err)
	}
	photos := s.photoSearch()
	photos.Browser, err = search.NewBrowser(ctx, photos.Service)
	if err != nil {
		t.Fatal(err)
	}
	handler := s.Handler()
	call := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer admin")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}
	edit := call("PATCH", "/api/v1/photo-state", fmt.Sprintf(`{"ids":["%d"],"archived":true}`, f.ID))
	if edit.Code != 204 {
		t.Fatalf("edit = %d %s", edit.Code, edit.Body)
	}
	// Simulate an unavailable AI index. Previously even a cached timeline
	// opened a read transaction against it on every summary and month.
	if err := idx.Close(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ path, want string }{
		{"/api/v1/places", `"bounds":[135,35,135,35]`},
		{"/api/v1/map?zoom=2", `"clusters":[{`},
		{"/api/v1/people", `"people":[]`},
		{"/api/v1/summary", `"pictures":1`},
		{"/api/v1/search/status", `"enabled":true`},
		{"/api/v1/albums", `"albums":[]`},
		{"/api/v1/timeline", `"total":0`},
		{"/api/v1/timeline?collection=archive", `"total":1`},
		{"/api/v1/timeline/" + f.Modified.Format("2006-01") + "?collection=archive", fmt.Sprintf(`"id":"%d"`, f.ID)},
		{"/api/v1/files?source=iphone", `"photo.jpg"`},
	} {
		w := call("GET", tc.path, "")
		if w.Code != 200 || !strings.Contains(w.Body.String(), tc.want) {
			t.Errorf("%s = %d %s", tc.path, w.Code, w.Body)
		}
	}
}

func BenchmarkTimelineAfterIndexWrite(b *testing.B) {
	s, idx := newSearchServer(b)
	ctx := context.Background()
	vec := make([]float32, 768)
	for i := range vec {
		vec[i] = 0.035
	}
	for i := 0; i < 2048; i++ {
		sha := fmt.Sprintf("%064x", i)
		f := catalog.File{Source: "iphone", SourceItemID: sha, Path: fmt.Sprintf("photo-%d.jpg", i), SHA256: sha, Modified: time.Unix(1700000000+int64(i)*86400, 0)}
		if _, err := s.Engine.Catalog.PutFile(ctx, f, "", time.Now()); err != nil {
			b.Fatal(err)
		}
		if err := idx.Put(ctx, search.Entry{SHA256: sha, Embedding: vec, IndexedAt: time.Now()}); err != nil {
			b.Fatal(err)
		}
	}
	handler := s.Handler()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/timeline", nil)
	req.Header.Set("Authorization", "Bearer admin")
	for _, name := range []string{"synchronous", "published"} {
		b.Run(name, func(b *testing.B) {
			p := s.photoSearch()
			browser, err := search.NewBrowser(ctx, p.Service)
			if err != nil {
				b.Fatal(err)
			}
			if name == "published" {
				p.Browser = browser
			} else {
				p.Browser = nil
			}
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				b.StopTimer()
				err := idx.Put(ctx, search.Entry{SHA256: fmt.Sprintf("%064x", i+2048+b.N), Embedding: vec, IndexedAt: time.Now()})
				if err != nil {
					b.Fatal(err)
				}
				b.StartTimer()
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, req)
				if w.Code != 200 || !strings.Contains(w.Body.String(), `"total":2048`) {
					b.Fatal(w.Code)
				}
			}
		})
	}
}
