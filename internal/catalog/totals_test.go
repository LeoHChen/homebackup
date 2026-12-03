package catalog

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestSourceTotals(t *testing.T) {
	c, err := Open(filepath.Join(t.TempDir(), "catalog.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx := context.Background()
	now := time.Now()
	put := func(src, item, p string, size int64) File {
		f, err := c.PutFile(ctx, File{Source: src, SourceItemID: item, Path: p, Size: size, Modified: now, SHA256: item}, "", now)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	if got, err := c.SourceTotals(ctx); err != nil || len(got) != 0 {
		t.Fatalf("empty catalog: %v, %v", got, err)
	}
	a := put("files", "a", "a.txt", 10)
	put("files", "b", "b.txt", 20)
	put("iphone", "c", "2026/11/c.jpg", 30)
	if _, err := c.PutFolder(ctx, "files", "docs", func() string { return "dir1" }, now); err != nil {
		t.Fatal(err)
	}
	if err := c.MarkDeleted(ctx, a.ID, "trash/a.txt", now); err != nil {
		t.Fatal(err)
	}
	got, err := c.SourceTotals(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]Totals{
		"files":  {Files: 1, Bytes: 20, TrashedFiles: 1, TrashedBytes: 10},
		"iphone": {Files: 1, Bytes: 30},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("totals = %+v, want %+v", got, want)
	}

	// The totals are remembered until the catalog changes. What a caller
	// does with its copy changes nothing, and every change that the totals
	// count shows up at the next call.
	got["files"] = Totals{Files: 99}
	delete(got, "iphone")
	check := func(what string, want map[string]Totals) {
		t.Helper()
		for i := 0; i < 2; i++ { // counted, then remembered
			if got, err := c.SourceTotals(ctx); err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("%s (call %d): totals = %+v (%v), want %+v", what, i+1, got, err, want)
			}
		}
	}
	check("unchanged", want)
	if err := c.Undelete(ctx, a.ID, "a.txt"); err != nil {
		t.Fatal(err)
	}
	check("restored from the trash", map[string]Totals{"files": {Files: 2, Bytes: 30}, "iphone": {Files: 1, Bytes: 30}})
	put("files", "b", "b.txt", 25) // a new version of b.txt
	check("a file grew", map[string]Totals{"files": {Files: 2, Bytes: 35}, "iphone": {Files: 1, Bytes: 30}})
	if err := c.DeleteFile(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	check("a file removed for good", map[string]Totals{"files": {Files: 1, Bytes: 25}, "iphone": {Files: 1, Bytes: 30}})
	put("mac", "d", "d.bin", 1)
	check("a new source", map[string]Totals{"files": {Files: 1, Bytes: 25}, "iphone": {Files: 1, Bytes: 30}, "mac": {Files: 1, Bytes: 1}})
}
