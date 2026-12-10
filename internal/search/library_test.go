package search

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/LeoHChen/homebackup/internal/catalog"
)

func TestDateInName(t *testing.T) {
	for name, want := range map[string]string{
		"IMG_20240514_102233.jpg":               "2024-05-14T10:22:33",
		"2024-05-14 10.22.33.png":               "2024-05-14T10:22:33",
		"Screenshot 2023-03-04 at 10.11.12.png": "2023-03-04T10:11:12",
		"PXL_20230101_123456789.mp4":            "2023-01-01T12:34:56",
		"IMG-20190707-WA0007.jpg":               "2019-07-07T00:00:00",
		"signal-2022-11-30-18-05-01-123.jpg":    "2022-11-30T18:05:01",
		"IMG_1234.HEIC":                         "",
		"1586202301011234.jpg":                  "", // a long number that happens to hold a date
		"202301019.jpg":                         "",
		"20230231_101010.jpg":                   "", // no such day
		"20991231.jpg":                          "", // not yet
		"19700101.jpg":                          "",
	} {
		got, ok := dateInName(name)
		if s := got.Format("2006-01-02T15:04:05"); (want == "") == ok || (ok && s != want) {
			t.Errorf("%s: got %s, %v; want %q", name, s, ok, want)
		}
	}
}

func TestDateInFolder(t *testing.T) {
	for p, want := range map[string]string{
		"Photos/2024/2024-05/IMG_1.jpg":  "2024-05-01",
		"trips/2023-08-17/a.jpg":         "2023-08-17",
		"Photos/2022/misc/a.jpg":         "2022-01-01",
		"Photos/2022/2021-12/a.jpg":      "2021-12-01", // the month, though the year folder is nearer the top
		"Photos/Undated/100APPLE/a.jpg":  "",
		"2024-05/sub/2024-13/a.jpg":      "2024-05-01",
		"IMG_2024.jpg":                   "",
		"Photos/20240514/a.jpg":          "",
		"backup 2026-11-20/DCIM/IMG.jpg": "",
	} {
		got, ok := dateInFolder(p)
		if s := got.Format("2006-01-02"); (want == "") == ok || (ok && s != want) {
			t.Errorf("%s: got %s, %v; want %q", p, s, ok, want)
		}
	}
}

func TestBuildLibrary(t *testing.T) {
	t0 := time.Date(2024, 5, 14, 10, 0, 0, 0, time.UTC)
	added := time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC)
	var files []catalog.File
	metas := map[string]*Meta{}
	add := func(source, p, sha string, taken time.Time) {
		files = append(files, catalog.File{ID: int64(len(files) + 1), Source: source, Path: p, SHA256: sha, Modified: added})
		if !taken.IsZero() {
			metas[sha] = &Meta{Taken: taken}
		}
	}
	add("files", "Photos/2024/2024-05/IMG_0001.HEIC", "a", t0)
	add("files", "Photos/2024/2024-05/IMG_0001.MOV", "a-live", time.Time{})
	add("files", "Photos/2024/2024-05/IMG_0002.JPG", "b", time.Time{})                   // between two dated shots
	add("files", "Photos/2024/2024-05/IMG_0003.HEIC", "c", t0.Add(time.Hour))            // dated too, an hour later
	add("files", "Photos/2024/2024-05/IMG_0090.JPG", "d", time.Time{})                   // too far from any dated shot
	add("files", "Photos/2024/2024-05/clip.MP4", "e", t0.Add(2*time.Hour))               // a video of its own
	add("files", "Photos/Undated/IMG_7.JPG", "f", time.Time{})                           // nothing to go by
	add("files", "Old backup/IMG_0001.HEIC", "a", time.Time{})                           // a copy of "a"
	add("files", "Photos/2024/2024-06/IMG_0100.JPG", "s1", t0.AddDate(0, 1, 0))          // a stack of two,
	add("files", "Photos/2024/2024-06/IMG_0101.JPG", "s2", t0.AddDate(0, 1, 0).Add(3e9)) // "s2" is the cover
	add("files", "Photos/2024/2024-06/IMG_0200.JPG", "x1", t0.AddDate(0, 1, 1))          // of this stack only one is left
	add("files", "notes.txt", "n", time.Time{})
	add("files", "Lib.photoslibrary/resources/derivatives/IMG_0001.jpg", "g", time.Time{})
	add("phone", "2025/IMG_1.HEIC", "p", time.Time{})

	snap := &snapshot{metas: metas, bySHA: map[string]*doc{
		"s1": {sha: "s1", stack: &StackRef{ID: "st", Count: 2}}, "s2": {sha: "s2", stack: &StackRef{ID: "st", Count: 2, Cover: true}},
		"x1": {sha: "x1", stack: &StackRef{ID: "gone", Count: 2, Cover: true}},
	}}
	lib := buildLibrary(sortedByPath(files), map[string]string{"files": "drive", "phone": "device-upload"}, snap, nil, (&placeCache{}).of)

	got := map[string]*Item{}
	for _, it := range lib.Items {
		got[it.File.SHA256] = it
	}
	if len(lib.Items) != 10 || got["n"] != nil || got["g"] != nil || got["a-live"] != nil {
		t.Fatalf("%d items: %v", len(lib.Items), got)
	}
	for sha, want := range map[string]struct {
		from  string
		taken time.Time
	}{
		"a": {DateFromFile, t0}, "b": {DateFromNearby, t0}, "d": {DateFromFolder, time.Date(2024, 5, 1, 12, 0, 0, 0, time.UTC)},
		"e": {DateFromFile, t0.Add(2 * time.Hour)}, "f": {DateFromAdded, wallClock(added)}, "p": {DateFromSource, wallClock(added)},
	} {
		if it := got[sha]; it.DateFrom != want.from || !it.Taken.Equal(want.taken) {
			t.Errorf("%s: %s %v, want %s %v", sha, it.DateFrom, it.Taken, want.from, want.taken)
		}
	}
	if a := got["a"]; a.Copies != 2 || a.File.Path != "Photos/2024/2024-05/IMG_0001.HEIC" || a.Live == nil || a.Live.SHA256 != "a-live" {
		t.Errorf("a = %+v", a)
	}
	if lib.ByFile(files[1]) != got["a"] || lib.ByFile(files[7]) != got["a"] {
		t.Error("the Live Photo video and the copy do not lead to the photo")
	}
	// Stacks: the cover is the tile; a stack with one picture left is no stack.
	if got["s1"].Tile || !got["s2"].Tile || got["s2"].Stack.Count != 2 || got["x1"].Stack != nil || !got["x1"].Tile {
		t.Errorf("stacks: s1 %+v, s2 %+v, x1 %+v", got["s1"], got["s2"], got["x1"])
	}
	// Newest first, by month.
	var months []Month
	months = append(months, lib.Months...)
	want := []Month{{"2026-11", 2}, {"2024-06", 2}, {"2024-05", 5}}
	if len(months) != len(want) {
		t.Fatalf("months = %v", months)
	}
	for i := range want {
		if months[i] != want[i] {
			t.Errorf("months = %v, want %v", months, want)
			break
		}
	}
	if lib.Tiles() != 9 || lib.Month("2024-05")[0].File.SHA256 != "e" {
		t.Errorf("tiles = %d, first of May = %+v", lib.Tiles(), lib.Month("2024-05")[0])
	}
}

func sortedByPath(fs []catalog.File) []catalog.File {
	out := append([]catalog.File(nil), fs...)
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && (out[j].Source < out[j-1].Source || (out[j].Source == out[j-1].Source && out[j].Path < out[j-1].Path)); j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

// Dates and places are read for every picture, also while the model server
// is away and nothing can be described.
func TestMetaIsReadWithoutTheModel(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.fake.down.Store(true)
	e.put(t, "IMG_1.png", pngOf(red, 0))
	if _, err := e.ix.Pass(ctx); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Pass with the model away = %v", err)
	}
	f, err := e.eng.Catalog.LiveFileByPath(ctx, "iphone", "IMG_1.png")
	if err != nil {
		t.Fatal(err)
	}
	m, ok, err := e.idx.MetaOf(ctx, f.SHA256)
	if err != nil || !ok || m.Width == 0 || m.Bytes != f.Size || len(m.Look) == 0 || m.Video {
		t.Fatalf("meta = %+v, %v, %v", m, ok, err)
	}
	lib, err := e.svc.Library(ctx)
	if err != nil || lib.Tiles() != 1 || lib.Items[0].DateFrom != DateFromSource {
		t.Fatalf("library = %+v, %v", lib, err)
	}
	// Once the model is back the picture is described; its facts are not read again.
	e.fake.down.Store(false)
	if n, err := e.ix.Pass(ctx); err != nil || n != 1 {
		t.Fatalf("Pass = %d, %v", n, err)
	}
	if vers, _ := e.idx.MetaVersions(ctx); vers[f.SHA256] != MetaCurrent {
		t.Errorf("versions = %v", vers)
	}
}

func TestBrowserPublishesCompletedRefresh(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	b, err := NewBrowser(ctx, e.svc)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	f := catalog.File{Source: "iphone", SourceItemID: "one", SHA256: "one", Path: "one.jpg", Modified: now}
	if _, err := e.eng.Catalog.PutFile(ctx, f, "", now); err != nil {
		t.Fatal(err)
	}
	old := b.Collections()
	if err := b.refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if old.Timeline.Pictures != 0 || b.Collections().Timeline.Pictures != 1 {
		t.Fatal("refresh changed the old view or missed the new file")
	}
	favorite := catalog.Origin{SHA256: f.SHA256, Favorite: true}
	if err := e.eng.Catalog.PutOrigin(ctx, favorite, now); err != nil {
		t.Fatal(err)
	}
	if err := b.refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if b.Collections().Favorites.Pictures != 1 {
		t.Fatal("origin-only update was lost")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := b.refresh(cancelled); err == nil || b.Collections().Favorites.Pictures != 1 {
		t.Fatal("failed refresh must retain the published view")
	}
}
