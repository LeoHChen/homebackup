package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/LeoHChen/homebackup/internal/search"
)

func TestPlacesAndMap(t *testing.T) {
	e, idx := newSearchEnv(t)
	ctx := context.Background()
	put := func(name string, day int, lat, lon float64) FileJSON {
		t.Helper()
		code, body := e.upload(t, "admin", map[string]any{"source": "files", "path": "Photos/" + name}, []byte(name))
		if code != 201 && code != 200 {
			t.Fatalf("upload %s = %d %s", name, code, body)
		}
		f := decode[FileJSON](t, body)
		m := search.Meta{Taken: time.Date(2024, 5, day, 10, 0, 0, 0, time.UTC), HasGPS: lat != 0 || lon != 0, Lat: lat, Lon: lon}
		if err := idx.SetMeta(ctx, f.SHA256, m); err != nil {
			t.Fatal(err)
		}
		return f
	}
	k1 := put("kyoto1.jpg", 1, 35.0116, 135.7681)
	k2 := put("kyoto2.jpg", 2, 35.0394, 135.7292)
	dv := put("denver.jpg", 3, 39.7392, -104.9903)
	put("nowhere.jpg", 4, 0, 0)

	if resp, _ := e.req(t, "GET", "/api/v1/places", "", nil, nil); resp.StatusCode != 401 {
		t.Fatalf("unauthenticated = %d", resp.StatusCode)
	}
	_, b := e.req(t, "GET", "/api/v1/places", "admin", nil, nil)
	pl := decode[struct {
		Pictures, Located, TownCount int
		Countries, Regions, Towns    []PlaceGroupJSON
		Tiles                        *MapTiles
	}](t, b)
	if pl.Pictures != 4 || pl.Located != 3 || pl.TownCount != 2 || len(pl.Countries) != 2 || pl.Tiles != nil {
		t.Fatalf("places = %s", b)
	}
	kyoto := pl.Towns[0]
	if kyoto.Label != "Kyoto, Japan" || kyoto.Count != 2 || kyoto.Cover != k2.ID || kyoto.Kind != "town" || kyoto.Lat == nil ||
		kyoto.First != "2024-05-01T10:00:00" || kyoto.Last != "2024-05-02T10:00:00" || pl.Countries[0].Name != "Japan" || pl.Countries[0].Lat != nil {
		t.Errorf("kyoto = %+v, countries = %+v", kyoto, pl.Countries)
	}

	// The pictures of a place, newest first, and of a box of coordinates.
	_, b = e.req(t, "GET", "/api/v1/places/photos?place="+url.QueryEscape(kyoto.Key), "admin", nil, nil)
	ph := decode[struct {
		Total int
		Items []TimelineItemJSON
		Place *PlaceGroupJSON
	}](t, b)
	if ph.Total != 2 || len(ph.Items) != 2 || ph.Items[0].ID != k2.ID || ph.Items[1].ID != k1.ID || ph.Place == nil || ph.Place.Label != "Kyoto, Japan" {
		t.Errorf("photos in kyoto = %s", b)
	}
	_, b = e.req(t, "GET", "/api/v1/places/photos?place=US.CO&limit=1&offset=0", "admin", nil, nil)
	if ph := decode[struct {
		Total int
		Items []TimelineItemJSON
	}](t, b); ph.Total != 1 || ph.Items[0].ID != dv.ID {
		t.Errorf("photos in Colorado = %s", b)
	}
	_, b = e.req(t, "GET", "/api/v1/places/photos?bbox=-110,35,-100,45", "admin", nil, nil)
	if !strings.Contains(string(b), `"total":1`) || !strings.Contains(string(b), fmt.Sprintf(`"id":%q`, dv.ID)) {
		t.Errorf("photos in a box = %s", b)
	}
	for _, bad := range []string{"place=FR", "bbox=1,2,3", "bbox=0,50,10,40", "bbox=a,b,c,d", "bbox=-200,0,0,10", "limit=0", "offset=-1"} {
		want := 400
		if bad == "place=FR" {
			want = 404
		}
		if resp, _ := e.req(t, "GET", "/api/v1/places/photos?"+bad, "admin", nil, nil); resp.StatusCode != want {
			t.Errorf("%s = %d, want %d", bad, resp.StatusCode, want)
		}
	}

	// The map: the world at a low zoom has one cluster per town.
	_, b = e.req(t, "GET", "/api/v1/map?zoom=2", "admin", nil, nil)
	mp := decode[struct {
		Total, Located int
		Clusters       []ClusterJSON
	}](t, b)
	if mp.Total != 3 || mp.Located != 3 || len(mp.Clusters) != 2 || mp.Clusters[0].Count != 2 || mp.Clusters[0].Cover != k2.ID ||
		mp.Clusters[0].Place != "Kyoto, Japan" || mp.Clusters[0].Box != [4]float64{135.7292, 35.0116, 135.7681, 35.0394} {
		t.Errorf("map = %s", b)
	}
	_, b = e.req(t, "GET", "/api/v1/map?zoom=15&bbox=135,34,136,36", "admin", nil, nil)
	if mp := decode[struct{ Clusters []ClusterJSON }](t, b); len(mp.Clusters) != 2 {
		t.Errorf("close up = %s", b)
	}
	if resp, _ := e.req(t, "GET", "/api/v1/map?zoom=40", "admin", nil, nil); resp.StatusCode != 400 {
		t.Errorf("zoom 40 = %d", resp.StatusCode)
	}
	_, b = e.req(t, "GET", "/api/v1/map/labels?bbox=129,30,146,46&limit=3", "admin", nil, nil)
	if lb := decode[struct {
		Places []struct {
			Name       string
			Population int
		}
	}](t, b); len(lb.Places) != 3 || lb.Places[0].Population < lb.Places[2].Population {
		t.Errorf("labels = %s", b)
	}
	// The outlines travel compressed; the client here undoes that itself.
	resp, b := e.req(t, "GET", "/api/v1/map/world", "admin", nil, nil)
	var world struct{ Land []json.RawMessage }
	if err := json.Unmarshal(b, &world); err != nil || resp.StatusCode != 200 || len(world.Land) < 200 {
		t.Errorf("world = %d, %d countries, %v", resp.StatusCode, len(world.Land), err)
	}

	// The viewer's facts name the place.
	_, b = e.req(t, "GET", "/api/v1/files/"+k2.ID+"/info", "admin", nil, nil)
	if info := decode[FileInfoJSON](t, b); info.Place == nil || info.Place.Label != "Kyoto, Japan" || info.Place.Town != "Kyoto" ||
		info.Place.CC != "JP" || info.Place.Key != kyoto.Key {
		t.Errorf("info = %s", b)
	}
}
