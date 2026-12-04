package api

import (
	"context"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/LeoHChen/homebackup/internal/catalog"
	"github.com/LeoHChen/homebackup/internal/search"
)

func TestManualAndTakeoutAlbums(t *testing.T) {
	e, _ := newSearchEnv(t)
	req := func(method, path string, data any, status int) []byte {
		t.Helper()
		resp, b := e.req(t, method, "/api/v1/"+path, "admin", jsonBody(data), nil)
		if resp.StatusCode != status {
			t.Fatalf("%s %s = %d %s, want %d", method, path, resp.StatusCode, b, status)
		}
		return b
	}
	upload := func(path, data string) FileJSON {
		t.Helper()
		_, b := e.upload(t, "admin", map[string]any{"source": "files", "path": path}, []byte(data))
		f := decode[FileJSON](t, b)
		if f.ID == "" {
			t.Fatalf("upload: %s", b)
		}
		return f
	}
	first := upload("a.jpg", "first")
	copy := upload("copy/a.jpg", "first")
	second := upload("b.jpg", "second")
	const title = "Trips / 夏?"
	if err := e.eng.Catalog.PutOrigin(context.Background(), catalog.Origin{SHA256: first.SHA256, Albums: []string{title}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if resp, _ := e.req(t, "GET", "/api/v1/albums", "", nil, nil); resp.StatusCode != 401 {
		t.Fatalf("unauthenticated list = %d", resp.StatusCode)
	}
	newAlbum := decode[map[string]string](t, req("POST", "albums", map[string]any{"title": title, "add": []string{first.ID, copy.ID}}, 201))
	path := "albums/" + newAlbum["id"]
	var list = decode[struct{ Albums []albumView }](t, req("GET", "albums", nil, 200))
	if len(list.Albums) != 2 {
		t.Fatalf("albums = %+v", list)
	}
	var imported string
	for _, a := range list.Albums {
		if a.Count != 1 || a.Title != title || a.Cover == "" {
			t.Fatalf("summary = %+v", a)
		}
		if a.Imported {
			imported = "albums/" + url.PathEscape(a.ID)
		}
	}
	detail := func(path string, count, length int) albumView {
		t.Helper()
		v := decode[struct {
			Album albumView
			Items []TimelineItemJSON
		}](t, req("GET", path, nil, 200))
		if v.Album.Count != count || len(v.Items) != length {
			t.Fatalf("%s = %+v", path, v)
		}
		return v.Album
	}
	detail(imported, 1, 1)
	req("PATCH", imported, map[string]any{"title": "changed"}, 403)
	req("DELETE", imported, nil, 403)
	req("PATCH", path, map[string]any{"title": "bad", "add": []string{second.ID, "999999"}}, 400)
	if a := detail(path, 1, 1); a.Title != title {
		t.Fatal("partial edit:", a)
	}
	req("PATCH", path, map[string]any{"title": "Weekend", "add": []string{second.ID}}, 200)
	req("PATCH", path, map[string]any{"add": []string{second.ID}}, 200)
	if a := detail(path+"?limit=1&offset=1", 2, 1); a.Title != "Weekend" {
		t.Fatal("rename:", a)
	}
	detail(path+"?offset=999999", 2, 0)
	req("DELETE", "files/"+second.ID, nil, 204)
	detail(path, 1, 1)
	n, _ := strconv.ParseInt(second.ID, 10, 64)
	if _, err := e.eng.RestoreTrash(context.Background(), n, "restored.jpg"); err != nil {
		t.Fatal(err)
	}
	detail(path, 2, 2)
	req("PATCH", path, map[string]any{"remove": []string{copy.ID}}, 200)
	detail(path, 1, 1)
	req("DELETE", path, nil, 204)
	req("GET", path, nil, 404)
	req("GET", "files/"+second.ID+"/content", nil, 200)
	detail(imported, 1, 1)
}

func TestAlbumVideoBecomesLivePhoto(t *testing.T) {
	e, _ := newSearchEnv(t)
	_, b := e.upload(t, "admin", map[string]any{"source": "files", "path": "pair.mov"}, []byte("video"))
	video := decode[FileJSON](t, b)
	resp, b := e.req(t, "POST", "/api/v1/albums", "admin", jsonBody(map[string]any{"title": "Live", "add": []string{video.ID}}), nil)
	if resp.StatusCode != 201 {
		t.Fatal(string(b))
	}
	path := "/api/v1/albums/" + decode[map[string]string](t, b)["id"]
	_, b = e.upload(t, "admin", map[string]any{"source": "files", "path": "pair.jpg"}, []byte("photo"))
	still := decode[FileJSON](t, b)
	_, b = e.req(t, "GET", path, "admin", nil, nil)
	var v = decode[struct{ Items []TimelineItemJSON }](t, b)
	if len(v.Items) != 1 || v.Items[0].ID != still.ID || !v.Items[0].Live {
		t.Fatal(string(b))
	}
	resp, b = e.req(t, "PATCH", path, "admin", jsonBody(map[string]any{"remove": []string{still.ID}}), nil)
	if resp.StatusCode != 200 {
		t.Fatal(string(b))
	}
	_, b = e.req(t, "GET", path, "admin", nil, nil)
	if len(decode[struct{ Items []TimelineItemJSON }](t, b).Items) != 0 {
		t.Fatal(string(b))
	}
}

func TestAutomaticAlbums(t *testing.T) {
	e, idx := newSearchEnv(t)
	ctx := context.Background()
	req := func(method, path string, data any, status int) []byte {
		t.Helper()
		resp, b := e.req(t, method, "/api/v1/"+path, "admin", jsonBody(data), nil)
		if resp.StatusCode != status {
			t.Fatalf("%s %s = %d, want %d: %s", method, path, resp.StatusCode, status, b)
		}
		return b
	}
	firstDay := time.Date(2024, 3, 1, 23, 59, 0, 0, time.UTC)
	photo := func(name string, day time.Time) FileJSON {
		t.Helper()
		_, b := e.upload(t, "admin", map[string]any{"source": "files", "path": name}, []byte(name))
		f := decode[FileJSON](t, b)
		if err := idx.SetMeta(ctx, f.SHA256, search.Meta{Taken: day, HasGPS: true, Lat: 35.01, Lon: 135.77}); err != nil {
			t.Fatal(err)
		}
		if err := idx.Put(ctx, search.Entry{SHA256: f.SHA256, Labels: search.Labels{Tags: []string{"dogs"}}, IndexedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		if err := e.eng.Catalog.PutOrigin(ctx, catalog.Origin{SHA256: f.SHA256, People: []string{"Anna"}}, time.Now()); err != nil {
			t.Fatal(err)
		}
		return f
	}
	first := photo("first.jpg", firstDay)
	create := func(title string, r catalog.AlbumRule) string {
		return "albums/" + decode[map[string]string](t, req("POST", "albums", map[string]any{"title": title, "rule": r}, 201))["id"]
	}
	assertItems := func(path string, ids ...string) {
		t.Helper()
		result := decode[struct {
			Album albumView
			Items []TimelineItemJSON
		}](t, req("GET", path, nil, 200))
		if result.Album.Rule == nil || result.Album.Count != len(ids) || len(result.Items) != len(ids) {
			t.Fatalf("%s: %+v", path, result)
		}
		for i, id := range ids {
			if result.Items[i].ID != id {
				t.Fatalf("%s: item %d = %s, want %s", path, i, result.Items[i].ID, id)
			}
		}
	}
	date := create("March", catalog.AlbumRule{Kind: "date", From: "2024-03-01", Through: "2024-03-01"})
	tag := create("Dogs", catalog.AlbumRule{Kind: "tag", Value: " Dog "})
	person := create("Anna", catalog.AlbumRule{Kind: "person", Value: "anna"})
	place := create("Japan", catalog.AlbumRule{Kind: "place", Value: "JP"})
	for _, path := range []string{date, tag, person, place} {
		assertItems(path, first.ID)
	}
	second := photo("second.jpg", firstDay.Add(time.Minute))
	assertItems(date, first.ID)
	for _, path := range []string{tag, person, place} {
		assertItems(path, second.ID, first.ID)
	}
	req("PATCH", date, map[string]any{"rule": catalog.AlbumRule{Kind: "date", From: "2024-03-02"}}, 200)
	assertItems(date, second.ID)
	req("PATCH", date, map[string]any{"rule": catalog.AlbumRule{Kind: "date", From: "2024-03-02", Through: "2024-03-01"}}, 400)
	for _, rule := range []catalog.AlbumRule{{Kind: "date"}, {Kind: "date", Through: "2023-02-29"}, {Kind: "tag", Value: " "}, {Kind: "other", Value: "abc"}} {
		req("POST", "albums", map[string]any{"title": "Invalid", "rule": rule}, 400)
	}
	req("PATCH", date, map[string]any{"add": []string{first.ID}}, 400)
	req("POST", "albums", map[string]any{"title": "Mixed", "rule": catalog.AlbumRule{Kind: "tag", Value: "dogs"}, "add": []string{first.ID}}, 400)
	assertItems(date, second.ID)
	manual := "albums/" + decode[map[string]string](t, req("POST", "albums", map[string]any{"title": "Keep", "add": []string{first.ID}}, 201))["id"]
	req("PATCH", manual, map[string]any{"title": "Discard", "rule": catalog.AlbumRule{Kind: "tag", Value: "dogs"}}, 400)
	if a := decode[struct{ Album albumView }](t, req("GET", manual, nil, 200)).Album; a.Title != "Keep" || a.Count != 1 || a.Rule != nil {
		t.Fatalf("manual changed: %+v", a)
	}
	req("DELETE", "files/"+first.ID, nil, 204)
	assertItems(tag, second.ID)
	req("PATCH", tag, map[string]any{"rule": catalog.AlbumRule{Kind: "tag", Value: "trees"}}, 200)
	assertItems(tag)
	req("DELETE", tag, nil, 204)
	req("GET", tag, nil, 404)
	req("GET", "files/"+second.ID+"/content", nil, 200)
}
