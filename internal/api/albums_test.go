package api

import (
	"context"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/LeoHChen/homebackup/internal/catalog"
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
