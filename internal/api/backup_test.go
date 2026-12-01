package api

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/LeoHChen/homebackup/internal/catalog"
	"github.com/LeoHChen/homebackup/internal/search"
)

func TestBackupSkipsWhatTheServerHolds(t *testing.T) {
	e, idx := newSearchEnv(t)
	ctx := context.Background()
	// A photo that came from a computer, into the files.
	code, body := e.upload(t, "admin", map[string]any{"source": "files", "path": "Photos/2024/2024-05/IMG_0001.HEIC"}, []byte("original one"))
	if code != 201 && code != 200 {
		t.Fatalf("upload = %d %s", code, body)
	}
	inFiles := decode[FileJSON](t, body)
	taken := time.Date(2024, 5, 14, 17, 22, 33, 0, time.UTC) // 10:22:33 in California
	if err := idx.SetMeta(ctx, inFiles.SHA256, search.Meta{Taken: time.Date(2024, 5, 14, 10, 22, 33, 0, time.UTC), HasZone: true, ZoneMin: -420}); err != nil {
		t.Fatal(err)
	}
	// One from a camera that does not record its zone.
	_, body = e.upload(t, "admin", map[string]any{"source": "files", "path": "Photos/2024/2024-05/DSC_0002.JPG"}, []byte("camera picture"))
	camera := decode[FileJSON](t, body)
	if err := idx.SetMeta(ctx, camera.SHA256, search.Meta{Taken: time.Date(2024, 5, 14, 19, 0, 0, 0, time.UTC)}); err != nil {
		t.Fatal(err)
	}

	// The phone asks before fetching its originals: same name, size, and instant.
	type item = map[string]any
	ask := func(items ...item) []*struct{ SHA256, File string } {
		t.Helper()
		resp, b := e.req(t, "POST", "/api/v1/backup/known", "admin", jsonBody(map[string]any{"items": items}), nil)
		if resp.StatusCode != 200 {
			t.Fatalf("known = %d %s", resp.StatusCode, b)
		}
		return decode[struct {
			Known []*struct{ SHA256, File string }
		}](t, b).Known
	}
	known := ask(
		item{"name": "IMG_0001.HEIC", "size": 12, "taken": taken},                                                    // it
		item{"name": "img_0001.heic", "size": 12, "taken": taken.Add(time.Second)},                                   // the name's case and a second do not matter
		item{"name": "IMG_0001.HEIC", "size": 13, "taken": taken},                                                    // another size
		item{"name": "IMG_0001.HEIC", "size": 12, "taken": taken.Add(time.Hour)},                                     // another moment
		item{"name": "IMG_0002.HEIC", "size": 12, "taken": taken},                                                    // another name
		item{"name": "DSC_0002.JPG", "size": 14, "taken": taken.Add(-22*time.Minute - 33*time.Second + 9*time.Hour)}, // 19:00 on some clock a whole number of quarter hours away
		item{"name": "DSC_0002.JPG", "size": 14, "taken": taken.Add(7 * time.Minute)},                                // no zone puts these at the same instant
		item{"name": "", "size": 0},
	)
	if len(known) != 8 || known[0] == nil || known[0].SHA256 != inFiles.SHA256 || known[0].File != inFiles.ID || known[1] == nil ||
		known[2] != nil || known[3] != nil || known[4] != nil || known[5] == nil || known[5].SHA256 != camera.SHA256 || known[6] != nil || known[7] != nil {
		t.Fatalf("known = %+v", known)
	}

	// The phone uploads a photo the server holds: nothing is stored again,
	// whatever the asset is called there.
	code, body = e.upload(t, "admin", map[string]any{"source": "iphone", "assetId": "A1/L0/001", "path": "2024/05/IMG_0001.HEIC"}, []byte("original one"))
	got := decode[struct {
		Status string
		File   FileJSON
	}](t, body)
	if code != 200 || got.Status != "exists" || got.File.ID != inFiles.ID || got.File.Source != "files" {
		t.Fatalf("upload of held content = %d %s", code, body)
	}
	if _, err := e.eng.Catalog.FileBySourceItem(ctx, "iphone", "A1/L0/001"); err == nil {
		t.Error("the photo was stored a second time")
	}
	// A new photo is stored, and found by the capture time the phone gave.
	created := time.Date(2026, 11, 30, 8, 0, 0, 0, time.UTC)
	code, body = e.upload(t, "admin", map[string]any{"source": "iphone", "assetId": "A2/L0/001", "path": "2026/11/IMG_0100.HEIC", "created": created}, []byte("a new photo"))
	if code != 200 && code != 201 {
		t.Fatalf("upload = %d %s", code, body)
	}
	fresh := decode[FileJSON](t, body)
	if k := ask(item{"name": "IMG_0100.HEIC", "size": 11, "taken": created}); k[0] == nil || k[0].SHA256 != fresh.SHA256 {
		t.Errorf("the phone's own upload is not known: %+v", k)
	}
	// A source told to keep copies stores it anyway.
	e.eng.KeepCopies("iphone", true)
	if code, body = e.upload(t, "admin", map[string]any{"source": "iphone", "assetId": "A3", "path": "2024/05/IMG_0001 again.HEIC"}, []byte("original one")); decode[FileJSON](t, body).Source != "iphone" {
		t.Errorf("with copies kept = %d %s", code, body)
	}
	e.eng.KeepCopies("iphone", false)

	// What is safe to delete from the phone: held, in a place that keeps it, on disk.
	check := func(shas ...string) (held, missing []string) {
		t.Helper()
		resp, b := e.req(t, "POST", "/api/v1/backup/check", "admin", jsonBody(map[string]any{"sha256": shas}), nil)
		if resp.StatusCode != 200 {
			t.Fatalf("check = %d %s", resp.StatusCode, b)
		}
		r := decode[struct{ Held, Missing []string }](t, b)
		return r.Held, r.Missing
	}
	never := sum([]byte("never uploaded"))
	held, missing := check(fresh.SHA256, never, camera.SHA256)
	if len(held) != 2 || held[0] != fresh.SHA256 || held[1] != camera.SHA256 || len(missing) != 1 || missing[0] != never {
		t.Fatalf("check = %v, %v", held, missing)
	}
	// The file is gone from the disk although the catalog lists it.
	p, _ := e.eng.Store.DataPath("iphone", "2026/11/IMG_0100.HEIC")
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if held, missing := check(fresh.SHA256); len(held) != 0 || len(missing) != 1 {
		t.Errorf("a file missing on disk counts as held: %v", held)
	}
	// In the trash it is not held either.
	if resp, b := e.req(t, "DELETE", "/api/v1/files/"+camera.ID, "admin", nil, nil); resp.StatusCode >= 300 {
		t.Fatalf("delete = %d %s", resp.StatusCode, b)
	}
	if held, _ := check(camera.SHA256); len(held) != 0 {
		t.Errorf("a trashed file counts as held")
	}
	if resp, _ := e.req(t, "POST", "/api/v1/backup/check", "admin", jsonBody(map[string]any{"sha256": []string{"xyz"}}), nil); resp.StatusCode != 400 {
		t.Errorf("a bad fingerprint = %d", resp.StatusCode)
	}
	if resp, _ := e.req(t, "POST", "/api/v1/backup/check", "", jsonBody(map[string]any{"sha256": []string{}}), nil); resp.StatusCode != 401 {
		t.Errorf("unauthenticated = %d", resp.StatusCode)
	}
}

func TestOriginFactsInTheViewer(t *testing.T) {
	e, idx := newSearchEnv(t)
	ctx := context.Background()
	_, body := e.upload(t, "admin", map[string]any{"source": "files", "path": "Photos/scan.jpg"}, []byte("a scan without any facts"))
	f := decode[FileJSON](t, body)
	if err := e.eng.Catalog.PutOrigin(ctx, catalog.Origin{SHA256: f.SHA256, From: "google-photos", Taken: time.Date(2019, 7, 4, 3, 0, 0, 0, time.UTC),
		HasGPS: true, Lat: 35.0394, Lon: 135.7292, Description: "Kinkaku-ji with grandma", Albums: []string{"Japan 2019"}, People: []string{"Grandma"}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := idx.Put(ctx, search.Entry{SHA256: f.SHA256, Labels: search.Labels{Caption: "A golden temple beside a pond.", Tags: []string{"temple"}, Kind: "photo"}, IndexedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	_, b := e.req(t, "GET", "/api/v1/files/"+f.ID+"/info", "admin", nil, nil)
	info := decode[FileInfoJSON](t, b)
	if info.Note != "Kinkaku-ji with grandma" || len(info.Albums) != 1 || info.Albums[0] != "Japan 2019" || len(info.People) != 1 || info.From != "google-photos" ||
		info.Place == nil || info.Place.Label != "Kyoto, Japan" || info.Lat == nil || info.DateFrom != search.DateFromSource || info.Taken[:10] != "2019-07-03" && info.Taken[:10] != "2019-07-04" {
		t.Errorf("info = %s", b)
	}
	// The picture is on the map and in its place, and found by a word of
	// its description that the caption does not have.
	_, b = e.req(t, "GET", "/api/v1/places", "admin", nil, nil)
	if pl := decode[struct{ Located int }](t, b); pl.Located != 1 {
		t.Errorf("places = %s", b)
	}
	_, b = e.req(t, "GET", "/api/v1/search?q=grandma", "admin", nil, nil)
	if r := decode[struct{ Items []SearchItemJSON }](t, b); len(r.Items) != 1 || r.Items[0].File.ID != f.ID || r.Items[0].Place != "Kyoto, Japan" {
		t.Errorf("search = %s", b)
	}
}
