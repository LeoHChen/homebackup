package search

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestIndexReadsWhileWriterIsBusy(t *testing.T) {
	ix, err := OpenIndex(filepath.Join(t.TempDir(), "search.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	ctx := context.Background()
	if err := ix.Put(ctx, Entry{SHA256: "first", IndexedAt: time.Now(), Labels: Labels{Tags: []string{"beach"}}}); err != nil {
		t.Fatal(err)
	}

	tx, err := ix.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO media (sha256, tags, indexed_at) VALUES ('second', '["park"]', 1)`); err != nil {
		t.Fatal(err)
	}

	readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if stats, err := ix.Stats(readCtx); err != nil || stats.Indexed != 1 {
		t.Fatalf("stats during write = %+v, %v", stats, err)
	}
	if tags, err := ix.TopTags(readCtx, 10); err != nil || len(tags) != 1 || tags[0].Tag != "beach" {
		t.Fatalf("tags during write = %+v, %v", tags, err)
	}
	if _, err := ix.People(readCtx); err != nil {
		t.Fatalf("people during write: %v", err)
	}

	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if tags, err := ix.TopTags(ctx, 10); err != nil || len(tags) != 2 {
		t.Fatalf("tags after commit = %+v, %v", tags, err)
	}
}
