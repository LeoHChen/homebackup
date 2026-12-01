package catalog

import (
	"context"
	"errors"
	"path/filepath"
	"regexp"
	"testing"
	"time"
)

func TestShares(t *testing.T) {
	c, err := Open(filepath.Join(t.TempDir(), "catalog.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	put := func(p string) File {
		f, err := c.PutFile(ctx, File{Source: "files", SourceItemID: p, Path: p, Size: 1, Modified: now, SHA256: p}, "", now)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	a, b, other := put("Photos/a.jpg"), put("Photos/b.jpg"), put("Photos/private.jpg")
	exp := now.Add(24 * time.Hour)
	s, err := c.CreateShare(ctx, Share{Title: "Trip", ExpiresAt: &exp, Emails: []string{" Ann@Example.com ", "ann@example.com", ""}, AllowDownload: true},
		"4821", []int64{b.ID, a.ID, b.ID}, now)
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^[2-9a-km-zA-HJ-NP-Z]{12}$`).MatchString(s.ID) {
		t.Errorf("id = %q", s.ID)
	}
	if !s.HasPIN || s.Items != 2 || len(s.Emails) != 1 || s.Emails[0] != "ann@example.com" || !s.AllowDownload || s.PINVersion() == "" {
		t.Errorf("share = %+v", s)
	}
	if !s.AllowsEmail("ANN@example.com") || s.AllowsEmail("bob@example.com") || s.AllowsEmail("") {
		t.Error("AllowsEmail")
	}
	if !s.Open(now) || s.Open(exp) {
		t.Error("Open around the expiry")
	}

	// Files come back in the order given; only files of the share are reachable.
	fs, _ := c.ShareFiles(ctx, s.ID)
	if len(fs) != 2 || fs[0].ID != b.ID || fs[1].ID != a.ID {
		t.Errorf("files = %+v", fs)
	}
	if _, err := c.ShareFile(ctx, s.ID, other.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("a file outside the share: %v", err)
	}
	if f, err := c.ShareFile(ctx, s.ID, a.ID); err != nil || f.Path != "Photos/a.jpg" {
		t.Errorf("ShareFile = %+v, %v", f, err)
	}
	// A file moved to the trash drops out of the share.
	if err := c.MarkDeleted(ctx, a.ID, "/trash/a", now); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ShareFile(ctx, s.ID, a.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("trashed file still shared: %v", err)
	}
	if got, _ := c.GetShare(ctx, s.ID); got.Items != 1 {
		t.Errorf("items after trash = %d", got.Items)
	}

	// PIN: right, wrong, and locked after five wrong ones in a row.
	if ok, err := c.CheckSharePIN(ctx, s.ID, "4821", now); err != nil || !ok {
		t.Fatalf("right PIN: %v, %v", ok, err)
	}
	for i := range pinMaxFailures {
		if ok, err := c.CheckSharePIN(ctx, s.ID, "0000", now); err != nil || ok {
			t.Fatalf("wrong PIN #%d: %v, %v", i, ok, err)
		}
	}
	if _, err := c.CheckSharePIN(ctx, s.ID, "4821", now.Add(time.Minute)); !errors.Is(err, ErrShareLocked) {
		t.Errorf("after five wrong PINs the right one must wait: %v", err)
	}
	if ok, err := c.CheckSharePIN(ctx, s.ID, "4821", now.Add(pinLockout+time.Second)); err != nil || !ok {
		t.Errorf("after the lockout: %v, %v", ok, err)
	}
	if _, err := c.CheckSharePIN(ctx, "nosuchshare1", "1", now); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown share: %v", err)
	}
	// A share without a PIN accepts no PIN at all (it needs none).
	open, _ := c.CreateShare(ctx, Share{Title: "Open"}, "", []int64{b.ID}, now)
	if ok, _ := c.CheckSharePIN(ctx, open.ID, "", now); ok || open.HasPIN {
		t.Error("empty PIN matched a share without one")
	}

	// Views and revoking.
	_ = c.RecordShareView(ctx, s.ID, "ann@example.com", "203.0.113.9", now)
	_ = c.RecordShareView(ctx, s.ID, "", "", now.Add(time.Hour))
	got, _ := c.GetShare(ctx, s.ID)
	views, _ := c.ShareViews(ctx, s.ID, 10)
	if got.Views != 2 || got.LastView == nil || len(views) != 2 || views[1].Email != "ann@example.com" {
		t.Errorf("views = %d %+v", got.Views, views)
	}
	if err := c.RevokeShare(ctx, s.ID, now); err != nil {
		t.Fatal(err)
	}
	if got, _ := c.GetShare(ctx, s.ID); got.Open(now) || got.RevokedAt == nil {
		t.Error("revoked share is still open")
	}
	if err := c.RevokeShare(ctx, "nosuchshare1", now); !errors.Is(err, ErrNotFound) {
		t.Errorf("revoke unknown: %v", err)
	}
	if all, _ := c.ListShares(ctx); len(all) != 2 {
		t.Errorf("list = %d shares", len(all))
	}
	if _, err := c.CreateShare(ctx, Share{Title: "Empty"}, "", nil, now); err == nil {
		t.Error("a share without files should be refused")
	}
}
