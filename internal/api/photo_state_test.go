package api

import (
	"context"
	"testing"
	"time"

	"github.com/LeoHChen/homebackup/internal/catalog"
	"github.com/LeoHChen/homebackup/internal/search"
)

func TestFavoriteAndArchive(t *testing.T) {
	e, idx := newSearchEnv(t)
	ctx := context.Background()
	put := func(path, bytes string) FileJSON {
		t.Helper()
		status, b := e.upload(t, "admin", map[string]any{"source": "files", "path": path}, []byte(bytes))
		if status != 201 && status != 200 {
			t.Fatalf("upload %s: %d", path, status)
		}
		return decode[FileJSON](t, b)
	}
	call := func(method, path string, body any, status int) []byte {
		t.Helper()
		resp, b := e.req(t, method, "/api/v1/"+path, "admin", jsonBody(body), nil)
		if resp.StatusCode != status {
			t.Fatalf("%s %s: %d %s", method, path, resp.StatusCode, b)
		}
		return b
	}
	apply := func(field string, value bool, ids ...string) {
		t.Helper()
		call("PATCH", "photo-state", map[string]any{"ids": ids, field: value}, 204)
	}
	items := func(group string) []TimelineItemJSON {
		t.Helper()
		return decode[struct{ Items []TimelineItemJSON }](t, call("GET", "timeline/2024-05?collection="+group, nil, 200)).Items
	}
	info := func(id string) FileInfoJSON {
		return decode[FileInfoJSON](t, call("GET", "files/"+id+"/info", nil, 200))
	}
	video := put("2024-05/IMG_12.mov", "motion")
	if err := e.eng.Catalog.PutOrigin(ctx, catalog.Origin{SHA256: video.SHA256, Favorite: true}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := items("favorites"); len(got) != 1 || got[0].ID != video.ID {
		t.Fatalf("imported star: %+v", got)
	}
	apply("archived", true, video.ID)
	still := put("2024-05/IMG_12.jpg", "still")
	copy := put("Copies/portrait.jpg", "still")
	copyVideo := put("Copies/portrait.mov", "motion")
	other := put("2024-05/sky.jpg", "sky")
	text := put("2024-05/list.txt", "list")
	if err := idx.Put(ctx, search.Entry{SHA256: still.SHA256, Labels: search.Labels{Tags: []string{"portrait"}}, IndexedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{still.ID, video.ID, copy.ID, copyVideo.ID} {
		f := info(id)
		if !f.Archived || !f.Favorite {
			t.Fatalf("state of copy/Live Photo %s = %+v", id, f)
		}
	}
	album := decode[map[string]string](t, call("POST", "albums", map[string]any{"title": "Portraits", "add": []string{still.ID}}, 201))
	if got := items("archive"); len(got) != 1 || got[0].ID != still.ID || !got[0].Live || !got[0].Favorite {
		t.Fatalf("archived live photo: %+v", got)
	}
	if got := items("timeline"); len(got) != 1 || got[0].ID != other.ID {
		t.Fatalf("timeline: %+v", got)
	}
	if got := decode[struct{ Items []TimelineItemJSON }](t, call("GET", "albums/"+album["id"], nil, 200)); len(got.Items) != 1 || got.Items[0].ID != still.ID {
		t.Fatalf("album lost archive: %+v", got)
	}
	if got := decode[struct{ Items []SearchItemJSON }](t, call("GET", "search?tag=portrait", nil, 200)); len(got.Items) != 1 || got.Items[0].File.SHA256 != still.SHA256 {
		t.Fatalf("search lost archive: %+v", got)
	}
	apply("favorite", false, copyVideo.ID)
	if err := e.eng.Catalog.PutOrigin(ctx, catalog.Origin{SHA256: still.SHA256, Favorite: true}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := items("favorites"); len(got) != 0 {
		t.Fatalf("reimport undid local unstar: %+v", got)
	}
	if !info(still.ID).Archived {
		t.Fatal("unstar also unarchived")
	}
	call("PATCH", "photo-state", map[string]any{"ids": []string{still.ID, text.ID}, "archived": false}, 400)
	if !info(video.ID).Archived {
		t.Fatal("partial selection changed")
	}
	apply("archived", false, video.ID)
	apply("favorite", true, copy.ID, other.ID, copy.ID)
	apply("favorite", true, still.ID)
	if got := items("favorites"); len(got) != 2 {
		t.Fatalf("bulk stars: %+v", got)
	}
	apply("archived", true, still.ID, other.ID)
	empty := decode[struct {
		Total, Pictures int
		Months          []search.Month
	}](t, call("GET", "timeline", nil, 200))
	if empty.Total != 0 || empty.Pictures != 0 || empty.Months == nil || len(empty.Months) != 0 {
		t.Fatalf("empty timeline: %+v", empty)
	}
	if got := items("favorites"); len(got) != 2 {
		t.Fatalf("archived favorites disappeared: %+v", got)
	}
	for _, bad := range []any{map[string]any{"ids": []string{still.ID}}, map[string]any{"ids": []string{still.ID}, "favorite": "true"}, map[string]any{"ids": []string{}, "archived": false}} {
		call("PATCH", "photo-state", bad, 400)
	}
	call("GET", "timeline?collection=bad", nil, 400)
	if resp, _ := e.req(t, "PATCH", "/api/v1/photo-state", "", jsonBody(map[string]any{"ids": []string{still.ID}, "favorite": false}), nil); resp.StatusCode != 401 {
		t.Fatal("unauthenticated edit", resp.StatusCode)
	}
}

func TestArchivingStackCoverPromotesVisibleMember(t *testing.T) {
	e, idx := newSearchEnv(t)
	ctx := context.Background()
	taken := time.Date(2024, 6, 1, 12, 0, 0, 0, time.UTC)
	look := make([]byte, 16*16+8*8*3)
	for i := range look[:256] {
		look[i] = byte(i % 100)
	}
	for i, name := range []string{"one.jpg", "two.jpg", "three.jpg"} {
		_, b := e.upload(t, "admin", map[string]any{"source": "files", "path": name}, []byte(name))
		f := decode[FileJSON](t, b)
		if err := idx.Put(ctx, search.Entry{SHA256: f.SHA256, Labels: search.Labels{Caption: "Same view.", Tags: []string{"view"}}, IndexedAt: taken}); err != nil {
			t.Fatal(err)
		}
		if err := idx.SetMeta(ctx, f.SHA256, search.Meta{Taken: taken.Add(time.Duration(i) * time.Second), Look: look, Bytes: int64(i+1) * 100}); err != nil {
			t.Fatal(err)
		}
	}
	month := func(collection string) []TimelineItemJSON {
		_, b := e.req(t, "GET", "/api/v1/timeline/2024-06?collection="+collection, "admin", nil, nil)
		return decode[struct{ Items []TimelineItemJSON }](t, b).Items
	}
	before := month("timeline")
	if len(before) != 1 || before[0].Stack == nil || before[0].Stack.Count != 3 {
		t.Fatalf("unfiltered stack: %+v", before)
	}
	patch := func(id string) {
		resp, b := e.req(t, "PATCH", "/api/v1/photo-state", "admin", jsonBody(map[string]any{"ids": []string{id}, "archived": true, "favorite": true}), nil)
		if resp.StatusCode != 204 {
			t.Fatal(string(b))
		}
	}
	patch(before[0].ID)
	after := month("timeline")
	if len(after) != 1 || after[0].ID == before[0].ID || after[0].Stack == nil || after[0].Stack.Count != 2 {
		t.Fatalf("after archiving cover: %+v", after)
	}
	path := "/api/v1/stacks/" + before[0].Stack.ID
	_, b := e.req(t, "GET", path+"?collection=timeline", "admin", nil, nil)
	members := decode[struct{ Items []SearchItemJSON }](t, b).Items
	if len(members) != 2 {
		t.Fatalf("filtered stack: %s", b)
	}
	for _, m := range members {
		if m.File.ID == before[0].ID || m.Stack == nil || m.Stack.Count != 2 || m.Stack.Cover != (m.File.ID == after[0].ID) {
			t.Fatalf("wrong visible member: %+v", m)
		}
	}
	_, b = e.req(t, "GET", path, "admin", nil, nil)
	if len(decode[struct{ Items []SearchItemJSON }](t, b).Items) != 3 {
		t.Fatalf("full stack: %s", b)
	}
	patch(after[0].ID)
	for _, name := range []string{"timeline", "favorites", "archive"} {
		got := month(name)
		if (name == "timeline" && len(got) != 1) || (name != "timeline" && len(got) != 2) {
			t.Fatalf("%s: %+v", name, got)
		}
		for _, it := range got {
			if it.Stack != nil {
				t.Fatalf("%s unexpected stack: %+v", name, it)
			}
		}
	}
}
