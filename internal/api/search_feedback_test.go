package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/LeoHChen/homebackup/internal/search"
)

func TestRankedSearchPagesAndFeedback(t *testing.T) {
	e, idx := newSearchEnv(t)
	put := func(sha, caption string) {
		t.Helper()
		if err := idx.Put(context.Background(), search.Entry{SHA256: sha, Labels: search.Labels{Caption: caption, Tags: []string{"garden"}}, IndexedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	for i, caption := range []string{"garden path", "garden gate", "garden pond", "two women at a garden gate", "a garden fountain", "a garden fountain"} {
		name := fmt.Sprintf("flower%d.jpg", i)
		if i == 4 {
			name = "fountain.heic"
		}
		if i == 5 {
			name = "fountain.mov"
		}
		_, b := e.upload(t, "admin", map[string]any{"source": "iphone", "itemId": name, "path": name}, []byte(name))
		put(decode[FileJSON](t, b).SHA256, caption)
	}
	put(strings.Repeat("f", 64), "a missing garden")
	type results struct {
		Total      int
		Items      []SearchItemJSON
		Page       string
		Hidden     []hiddenSearchResult
		Understood UnderstoodJSON
	}
	q := "garden; no men or women"
	base := "/api/v1/search?q=" + url.QueryEscape(q) + "&plain=1"
	get := func(path string) results {
		t.Helper()
		r, b := e.req(t, "GET", path, "admin", nil, nil)
		if r.StatusCode != 200 {
			t.Fatalf("get %d %s", r.StatusCode, b)
		}
		return decode[results](t, b)
	}
	first := get(base + "&limit=1")
	if first.Total != 4 || len(first.Items) != 1 || first.Page == "" || len(first.Understood.Excluded) != 2 {
		t.Fatalf("first %+v", first)
	}
	next := "/api/v1/search?page=" + first.Page + "&limit=2&offset="
	second, third := get(next+"1"), get(next+"3")
	seen := map[string]bool{}
	for _, batch := range [][]SearchItemJSON{first.Items, second.Items, third.Items} {
		for _, it := range batch {
			if seen[it.File.ID] {
				t.Fatal("duplicate page hit")
			}
			seen[it.File.ID] = true
		}
	}
	if len(seen) != 4 || len(third.Items) != 1 || len(get(next+"4").Items) != 0 {
		t.Fatal("paging omitted a visible result")
	}
	rate := func(id, rating, reason string) {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{"query": q, "rating": rating, "reason": reason, "mode": "keyword", "rank": 1})
		r, b := e.req(t, "PUT", "/api/v1/search/feedback/"+id, "admin", bytes.NewReader(raw), nil)
		if r.StatusCode != 204 {
			t.Fatalf("rate %d %s", r.StatusCode, b)
		}
	}
	bad, good := first.Items[0].File.ID, third.Items[0].File.ID
	rate(bad, "bad", "excluded-subject")
	rate(good, "good", "")
	rate(good, "good", "")
	judged := get(base)
	if len(judged.Items) != 3 || judged.Total != 3 || judged.Items[0].File.ID != good || judged.Items[0].Rating != "good" {
		t.Fatalf("ratings %+v", judged)
	}
	for _, path := range []string{base, base + "&sort=newest", base + "&sort=oldest", "/api/v1/search?q=" + url.QueryEscape(strings.ToUpper("  "+q+"  ")) + "&plain=1", next + "0"} {
		p := get(path)
		if p.Total != 3 || len(p.Hidden) != 1 || p.Hidden[0].ID != bad || p.Hidden[0].Reason != "excluded-subject" {
			t.Fatalf("hidden feedback: %+v", p)
		}
		for _, it := range p.Items {
			if it.File.ID == bad {
				t.Fatalf("poor match returned: %s", path)
			}
		}
	}
	if p := get(next + "0&after=" + bad); len(p.Items) != 2 || p.Items[0].File.ID != second.Items[0].File.ID {
		t.Fatalf("skipped a photo after hidden anchor: %+v", p)
	}
	other := get("/api/v1/search?q=garden&plain=1")
	found := false
	for _, it := range other.Items {
		if it.Rating != "" {
			t.Fatal("feedback leaked to another search")
		}
		if it.File.ID == bad {
			found = true
		}
	}
	if !found || len(other.Hidden) != 0 {
		t.Fatal("different query lost the photo")
	}

	export := "/api/v1/search/feedback"
	r, b := e.req(t, "GET", export, "admin", nil, nil)
	if r.StatusCode != 200 || len(bytes.Split(bytes.TrimSpace(b), []byte("\n"))) != 2 || !bytes.Contains(b, []byte("caption")) {
		t.Fatalf("export %s", b)
	}
	rate(bad, "", "")
	if p := get(base); p.Total != 4 || len(p.Items) != 4 || len(p.Hidden) != 0 {
		t.Fatalf("undo did not restore the result: %+v", p)
	}
	if p := get(next + "0"); p.Items[0].File.ID != bad {
		t.Fatalf("undo did not restore the cached result: %+v", p)
	}
	if r, b := e.req(t, "GET", export, "admin", nil, nil); r.StatusCode != 200 || bytes.Contains(b, []byte("excluded-subject")) {
		t.Fatalf("undo failed %s", b)
	}
	for _, m := range []string{"GET", "PUT"} {
		path := export
		if m == "PUT" {
			path += "/" + bad
		}
		if r, _ := e.req(t, m, path, "", nil, nil); r.StatusCode != 401 {
			t.Fatal("unpaired access", m)
		}
	}
	if r, _ := e.req(t, "GET", "/api/v1/search?page=expired&offset=1", "admin", nil, nil); r.StatusCode != 410 {
		t.Fatal("missing expiration response")
	}
}
