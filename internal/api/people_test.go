package api

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/LeoHChen/homebackup/internal/search"
)

// faceOf makes the numbers of a face: who decides which way they point,
// n makes each face of that person a little different.
func faceOf(who, n int) search.FoundFace {
	v := make([]float32, 32)
	v[who] = 1
	v[16+n%16] = 0.3
	var sum float64
	for _, f := range v {
		sum += float64(f * f)
	}
	for i := range v {
		v[i] /= float32(math.Sqrt(sum))
	}
	return search.FoundFace{X: 0.4, Y: 0.2, W: 0.2, H: 0.3, Score: 0.9, Px: 150, Eyes: 0.45, Embedding: v}
}

func TestPeople(t *testing.T) {
	e, idx := newSearchEnv(t)
	ctx := context.Background()
	put := func(name string, day int, faces ...search.FoundFace) FileJSON {
		t.Helper()
		code, body := e.upload(t, "admin", map[string]any{"source": "files", "path": "Photos/" + name}, []byte(name))
		if code != 201 && code != 200 {
			t.Fatalf("upload %s = %d %s", name, code, body)
		}
		f := decode[FileJSON](t, body)
		if err := idx.SetMeta(ctx, f.SHA256, search.Meta{Taken: time.Date(2024, 5, day, 10, 0, 0, 0, time.UTC)}); err != nil {
			t.Fatal(err)
		}
		if err := idx.Put(ctx, search.Entry{SHA256: f.SHA256, Labels: search.Labels{Caption: "People on a beach.", Tags: []string{"beach"}, Kind: "photo"}, IndexedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		if err := idx.SetFaces(ctx, f.SHA256, "test", faces, time.Now()); err != nil {
			t.Fatal(err)
		}
		return f
	}
	a1 := put("a1.jpg", 1, faceOf(0, 1))
	put("a2.jpg", 2, faceOf(0, 2))
	both := put("both.jpg", 3, faceOf(0, 3), faceOf(1, 1))
	put("b2.jpg", 4, faceOf(1, 2))
	put("b3.jpg", 5, faceOf(1, 3))
	put("view.jpg", 6)
	if made, _, err := idx.GroupFaces(ctx); err != nil || made != 2 {
		t.Fatalf("GroupFaces made %d, %v", made, err)
	}

	if resp, _ := e.req(t, "GET", "/api/v1/people", "", nil, nil); resp.StatusCode != 401 {
		t.Fatalf("unauthenticated = %d", resp.StatusCode)
	}
	type list struct {
		Enabled                bool
		People                 []PersonJSON
		Hidden, Scanned, Faces int
	}
	_, b := e.req(t, "GET", "/api/v1/people", "admin", nil, nil)
	l := decode[list](t, b)
	if len(l.People) != 2 || l.Scanned != 6 || l.Faces != 6 || l.People[0].Pictures != 3 || l.People[0].Cover == nil || l.People[0].Name != "" ||
		l.People[0].First != "2024-05-01T10:00:00" && l.People[0].First != "2024-05-03T10:00:00" {
		t.Fatalf("people = %s", b)
	}
	// Which of the two is in a1?
	_, b = e.req(t, "GET", "/api/v1/files/"+a1.ID+"/info", "admin", nil, nil)
	info := decode[FileInfoJSON](t, b)
	if len(info.Faces) != 1 || info.Faces[0].Person == nil || info.Faces[0].W != 0.2 {
		t.Fatalf("faces in a1 = %s", b)
	}
	anna := info.Faces[0].Person.ID
	ben := l.People[0].ID
	if ben == anna {
		ben = l.People[1].ID
	}

	// Naming, and a person's pictures.
	resp, b := e.req(t, "PATCH", "/api/v1/people/"+anna, "admin", strings.NewReader(`{"name":" Anna "}`), nil)
	if p := decode[struct{ Person PersonJSON }](t, b).Person; resp.StatusCode != 200 || p.Name != "Anna" || p.Pictures != 3 {
		t.Fatalf("naming = %d %s", resp.StatusCode, b)
	}
	// Person albums also resolve locally named face groups without Takeout metadata.
	resp, b = e.req(t, "POST", "/api/v1/albums", "admin", jsonBody(map[string]any{
		"title": "Portraits", "rule": map[string]string{"kind": "person", "value": "anna"},
	}), nil)
	if resp.StatusCode != 201 {
		t.Fatalf("create person album: %s", b)
	}
	albumID := decode[map[string]string](t, b)["id"]
	_, b = e.req(t, "GET", "/api/v1/albums/"+albumID, "admin", nil, nil)
	if a := decode[struct{ Album albumView }](t, b).Album; a.Count != 3 || a.ID != albumID {
		t.Fatalf("person album: %s", b)
	}

	_, b = e.req(t, "GET", "/api/v1/people/"+anna+"/photos", "admin", nil, nil)
	ph := decode[struct {
		Total int
		Items []TimelineItemJSON
	}](t, b)
	if ph.Total != 3 || len(ph.Items) != 3 || ph.Items[0].ID != both.ID || ph.Items[2].ID != a1.ID {
		t.Fatalf("Anna's pictures = %s", b)
	}
	_, b = e.req(t, "GET", "/api/v1/people/"+anna+"/faces?order=best", "admin", nil, nil)
	fl := decode[struct {
		Total int
		Faces []FaceJSON
	}](t, b)
	if fl.Total != 3 || fl.Faces[0].File == "" {
		t.Fatalf("Anna's faces = %s", b)
	}
	_, b = e.req(t, "GET", "/api/v1/files/"+both.ID+"/info", "admin", nil, nil)
	if fs := decode[FileInfoJSON](t, b).Faces; len(fs) != 2 || fs[0].Person == nil || fs[1].Person == nil || (fs[0].Person.Name != "Anna") == (fs[1].Person.Name != "Anna") {
		t.Fatalf("faces in the picture of both = %s", b)
	}

	// A search that names her is limited to her pictures.
	_, b = e.req(t, "GET", "/api/v1/search?q=anna+on+the+beach", "admin", nil, nil)
	sr := decode[struct {
		Items      []SearchItemJSON
		Understood UnderstoodJSON
	}](t, b)
	if len(sr.Items) != 3 || len(sr.Understood.People) != 1 || sr.Understood.People[0] != "Anna" {
		t.Fatalf("search for anna = %s", b)
	}
	_, b = e.req(t, "GET", "/api/v1/search?q=photos+of+anna", "admin", nil, nil)
	if sr := decode[struct{ Items []SearchItemJSON }](t, b); len(sr.Items) != 3 {
		t.Fatalf("photos of anna = %s", b)
	}

	// The summary counts them.
	_, b = e.req(t, "GET", "/api/v1/summary", "admin", nil, nil)
	sm := decode[SummaryJSON](t, b)
	if sm.Pictures != 6 || sm.Photos != 6 || sm.PeopleCount != 1 || len(sm.People) != 1 || sm.People[0].Name != "Anna" || sm.Days != 6 || sm.Streak.Days != 6 ||
		sm.First != "2024-05-01T10:00:00" || len(sm.Years) != 1 || sm.Years[0].Photos != 6 || len(sm.Months) != 1 || sm.Kinds["photo"] != 6 {
		t.Fatalf("summary = %s", b)
	}

	// "These two are different" and a face taken out.
	resp, _ = e.req(t, "POST", "/api/v1/people/"+anna+"/different", "admin", strings.NewReader(`{"other":"`+ben+`"}`), nil)
	if resp.StatusCode != 204 {
		t.Fatalf("different = %d", resp.StatusCode)
	}
	resp, b = e.req(t, "POST", "/api/v1/faces/move", "admin", strings.NewReader(`{"faces":["`+fl.Faces[0].ID+`"],"person":"none"}`), nil)
	if resp.StatusCode != 200 {
		t.Fatalf("move = %d %s", resp.StatusCode, b)
	}
	_, b = e.req(t, "GET", "/api/v1/people/"+anna, "admin", nil, nil)
	if p := decode[struct{ Person PersonJSON }](t, b).Person; p.Pictures != 2 {
		t.Fatalf("Anna after a face was taken out = %s", b)
	}

	// The same name for the other one: the two become one. Hidden people
	// are left out of the list.
	resp, b = e.req(t, "PATCH", "/api/v1/people/"+ben, "admin", strings.NewReader(`{"name":"anna","hidden":true}`), nil)
	if p := decode[struct{ Person PersonJSON }](t, b).Person; resp.StatusCode != 200 || p.ID != anna || p.Pictures < 4 || p.Pictures > 5 {
		t.Fatalf("naming the second = %d %s", resp.StatusCode, b)
	}
	if resp, _ := e.req(t, "GET", "/api/v1/people/"+ben, "admin", nil, nil); resp.StatusCode != 404 {
		t.Errorf("the merged person = %d", resp.StatusCode)
	}
	if resp, _ := e.req(t, "PATCH", "/api/v1/people/"+anna, "admin", strings.NewReader(`{"hidden":true}`), nil); resp.StatusCode != 200 {
		t.Fatalf("hide = %d", resp.StatusCode)
	}
	_, b = e.req(t, "GET", "/api/v1/people", "admin", nil, nil)
	if l := decode[list](t, b); len(l.People) != 0 || l.Hidden != 1 {
		t.Errorf("people with Anna hidden = %s", b)
	}
	_, b = e.req(t, "GET", "/api/v1/people?hidden=1", "admin", nil, nil)
	if l := decode[list](t, b); len(l.People) != 1 || !l.People[0].Hidden {
		t.Errorf("people with hidden ones = %s", b)
	}
	for _, bad := range []string{`{"faces":[],"person":"none"}`, `{"faces":["1"],"person":"somebody"}`, `{"faces":["x"],"person":"none"}`} {
		if resp, _ := e.req(t, "POST", "/api/v1/faces/move", "admin", strings.NewReader(bad), nil); resp.StatusCode != 400 {
			t.Errorf("move %s = %d", bad, resp.StatusCode)
		}
	}
	if resp, _ := e.req(t, "POST", "/api/v1/faces/move", "admin", strings.NewReader(`{"faces":["99999"],"person":"none"}`), nil); resp.StatusCode != 404 {
		t.Errorf("moving a face that is not there = %d", resp.StatusCode)
	}
}
