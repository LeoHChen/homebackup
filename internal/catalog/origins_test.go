package catalog

import (
	"context"
	"testing"
	"time"
)

func TestOrigins(t *testing.T) {
	c := open(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	taken := time.Date(2019, 7, 4, 12, 0, 0, 0, time.UTC)
	stamp := func() int64 {
		t.Helper()
		s, err := c.OriginsStamp(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	empty := stamp()
	// Nothing to say is not stored.
	if err := c.PutOrigin(ctx, Origin{SHA256: "a", From: "google-photos"}, t0); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := c.OriginOf(ctx, "a"); ok || stamp() != empty {
		t.Error("an origin without facts was stored")
	}
	if err := c.PutOrigin(ctx, Origin{SHA256: "a", From: "google-photos", Taken: taken, HasGPS: true, Lat: 35.01, Lon: 135.77,
		Description: "The golden pavilion", Albums: []string{"Japan"}, People: []string{"Mom"}}, t0); err != nil {
		t.Fatal(err)
	}
	first := stamp()
	if first == empty {
		t.Error("the stamp did not change")
	}
	// The same picture met again in another album: albums and people add
	// up, what is not told again stays.
	if err := c.PutOrigin(ctx, Origin{SHA256: "a", Albums: []string{"Best of 2019", "Japan"}, People: []string{"Dad"}, Favorite: true}, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	o, ok, err := c.OriginOf(ctx, "a")
	if err != nil || !ok || o.From != "google-photos" || !o.Taken.Equal(taken) || !o.HasGPS || o.Lat != 35.01 || o.Lon != 135.77 ||
		o.Description != "The golden pavilion" || !equal(o.Albums, []string{"Best of 2019", "Japan"}) || !equal(o.People, []string{"Dad", "Mom"}) ||
		!o.Favorite || !o.UpdatedAt.Equal(t0.Add(time.Minute)) {
		t.Fatalf("origin = %+v, %v, %v", o, ok, err)
	}
	second := stamp()
	if second == first {
		t.Error("the stamp did not change with the albums")
	}
	// Telling it all again changes nothing.
	if err := c.PutOrigin(ctx, Origin{SHA256: "a", Albums: []string{"Japan"}, People: []string{"Mom"}}, t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if stamp() != second {
		t.Error("the stamp changed although nothing new was said")
	}
	// A picture without a place or a date.
	if err := c.PutOrigin(ctx, Origin{SHA256: "b", Description: "Scan of a letter"}, t0); err != nil {
		t.Fatal(err)
	}
	all, err := c.Origins(ctx)
	if err != nil || len(all) != 2 || all["b"].HasGPS || !all["b"].Taken.IsZero() || all["b"].Description != "Scan of a letter" || len(all["a"].Albums) != 2 {
		t.Errorf("origins = %+v, %v", all, err)
	}
	if _, ok, _ := c.OriginOf(ctx, "nope"); ok {
		t.Error("unknown content has an origin")
	}
}
