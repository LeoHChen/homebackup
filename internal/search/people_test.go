package search

import (
	"context"
	"fmt"
	"math/rand"
	"reflect"
	"testing"
	"time"
)

// faceMaker makes the numbers of faces: the faces of one person are alike
// (a cosine of about 0.73), those of two people are not (about 0).
type faceMaker struct {
	rnd   *rand.Rand
	bases map[string][]float32
}

func newFaceMaker() *faceMaker {
	return &faceMaker{rnd: rand.New(rand.NewSource(1)), bases: map[string][]float32{}}
}

func (m *faceMaker) unit() []float32 {
	v := make([]float32, 256)
	for i := range v {
		v[i] = float32(m.rnd.NormFloat64())
	}
	return normalize(v)
}

func (m *faceMaker) base(who string) []float32 {
	if m.bases[who] == nil {
		m.bases[who] = m.unit()
	}
	return m.bases[who]
}

// like sets who to look like another person: sideways times as much of
// something else as of them.
func (m *faceMaker) like(who, other string, sideways float32) {
	b, x := m.base(other), m.unit()
	v := make([]float32, len(b))
	for i := range v {
		v[i] = b[i] + sideways*x[i]
	}
	m.bases[who] = normalize(v)
}

func (m *faceMaker) face(who string) FoundFace {
	b, x := m.base(who), m.unit()
	v := make([]float32, len(b))
	for i := range v {
		v[i] = b[i] + 0.6*x[i]
	}
	return FoundFace{X: 0.4, Y: 0.3, W: 0.2, H: 0.25, Score: 0.9, Px: 120, Eyes: 0.45, Embedding: normalize(v)}
}

func (e *env) faces(t *testing.T, picture string, faces ...FoundFace) {
	t.Helper()
	if err := e.idx.SetFaces(context.Background(), picture, "test", faces, time.Now()); err != nil {
		t.Fatal(err)
	}
}

func (e *env) people(t *testing.T) *People {
	t.Helper()
	p, err := e.idx.People(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func sizes(p *People) []int {
	out := []int{}
	for _, ps := range p.Persons {
		out = append(out, len(ps.Faces))
	}
	return out
}

func TestGroupFaces(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	m := newFaceMaker()
	for i := range 6 {
		e.faces(t, fmt.Sprintf("a%d", i), m.face("a"))
	}
	for i := range 4 {
		e.faces(t, fmt.Sprintf("b%d", i), m.face("b"))
	}
	e.faces(t, "both", m.face("a"), m.face("b"))
	e.faces(t, "passer-by", m.face("c"))
	e.faces(t, "two of d", m.face("d"))
	e.faces(t, "two of d again", m.face("d")) // two faces are not a person yet
	e.faces(t, "nothing")

	made, attached, err := e.idx.GroupFaces(ctx)
	if err != nil || made != 2 || attached != 0 {
		t.Fatalf("GroupFaces = %d made, %d attached, %v", made, attached, err)
	}
	p := e.people(t)
	if got := sizes(p); !reflect.DeepEqual(got, []int{7, 5}) || p.Scanned != 15 || p.Faces != 15 {
		t.Fatalf("people have %v faces; %d pictures scanned, %d faces", got, p.Scanned, p.Faces)
	}
	a, b := p.Persons[0], p.Persons[1]
	if in := p.In("both"); len(in) != 2 || in[0].Person == in[1].Person {
		t.Errorf("the picture of both: %+v", in)
	}

	// Nothing new: nothing happens.
	if made, attached, err := e.idx.GroupFaces(ctx); err != nil || made+attached != 0 {
		t.Fatalf("second run = %d, %d, %v", made, attached, err)
	}

	// New pictures: a face joins its person, also a small one; a third
	// picture of d makes d a person, with the two faces from before.
	small := m.face("b")
	small.Px = 30
	e.faces(t, "a again", m.face("a"))
	e.faces(t, "b far away", small)
	e.faces(t, "d at last", m.face("d"))
	made, attached, err = e.idx.GroupFaces(ctx)
	if err != nil || made != 1 || attached != 2 {
		t.Fatalf("with new pictures = %d made, %d attached, %v", made, attached, err)
	}
	p = e.people(t)
	if got := sizes(p); !reflect.DeepEqual(got, []int{8, 6, 3}) {
		t.Fatalf("people have %v faces", got)
	}

	// A small face alone starts nobody, however many there are.
	for i := range 4 {
		f := m.face("e")
		f.Px = 30
		e.faces(t, fmt.Sprintf("e%d", i), f)
	}
	if made, _, err := e.idx.GroupFaces(ctx); err != nil || made != 0 {
		t.Fatalf("small faces made %d people, %v", made, err)
	}

	// The owner takes a face out: it stays out, and is not asked about again.
	out := p.Person(a.ID).Faces[0]
	if _, err := e.idx.MoveFaces(ctx, []int64{out.ID}, 0); err != nil {
		t.Fatal(err)
	}
	e.faces(t, "a once more", m.face("a"))
	if _, _, err := e.idx.GroupFaces(ctx); err != nil {
		t.Fatal(err)
	}
	p = e.people(t)
	if f := p.Face(out.ID); f.Person != 0 || !f.Fixed || len(p.Person(a.ID).Faces) != 8 {
		t.Errorf("the face taken out: %+v; a has %d faces", f, len(p.Person(a.ID).Faces))
	}
	// And puts it into a person of its own.
	own, err := e.idx.MoveFaces(ctx, []int64{out.ID}, -1)
	if err != nil || own <= 0 || own == a.ID {
		t.Fatalf("MoveFaces to a new person = %d, %v", own, err)
	}

	// Names: the same name twice is one person.
	if id, err := e.idx.NamePerson(ctx, a.ID, "Anna  Lee"); err != nil || id != a.ID {
		t.Fatalf("NamePerson = %d, %v", id, err)
	}
	if id, err := e.idx.NamePerson(ctx, own, "anna lee"); err != nil || id != a.ID {
		t.Fatalf("naming the second = %d, %v, want %d", id, err, a.ID)
	}
	p = e.people(t)
	if ps := p.Named("ANNA LEE"); ps == nil || ps.ID != a.ID || ps.Name != "Anna Lee" || len(ps.Faces) != 9 || p.Person(own) != nil {
		t.Errorf("Anna = %+v", ps)
	}
	if got := p.Names("both"); !reflect.DeepEqual(got, []string{"Anna Lee"}) {
		t.Errorf("names in the picture of both = %v", got)
	}
	// Merging by hand, hiding, and a cover.
	if err := e.idx.MergePeople(ctx, a.ID, []int64{b.ID}); err != nil {
		t.Fatal(err)
	}
	hide, cover := true, p.Person(a.ID).Faces[2].ID
	if err := e.idx.SetPerson(ctx, a.ID, &hide, &cover); err != nil {
		t.Fatal(err)
	}
	p = e.people(t)
	if ps := p.Person(a.ID); len(ps.Faces) != 15 || !ps.Hidden || ps.Cover != cover || p.Person(b.ID) != nil {
		t.Errorf("after the merge: %d faces, %+v", len(ps.Faces), ps)
	}
	if err := e.idx.MergePeople(ctx, a.ID, []int64{9999}); err != ErrNoPerson {
		t.Errorf("merging nobody = %v", err)
	}
}

func TestSuggestions(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	m := newFaceMaker()
	// The same child years apart: alike, but not enough to be one group.
	m.like("kid later", "kid", 1.8)
	// A sister: as alike, but in pictures together with the kid.
	m.like("sister", "kid", 1.8)
	for i := range 5 {
		e.faces(t, fmt.Sprintf("early%d", i), m.face("kid"), m.face("sister"))
		e.faces(t, fmt.Sprintf("late%d", i), m.face("kid later"))
		e.faces(t, fmt.Sprintf("other%d", i), m.face("stranger"))
	}
	if made, _, err := e.idx.GroupFaces(ctx); err != nil || made != 4 {
		t.Fatalf("GroupFaces made %d, %v", made, err)
	}
	p := e.people(t)
	kid, later := p.Person(p.In("early0")[0].Person), p.Person(p.In("late0")[0].Person)
	sister := p.Person(p.In("early0")[1].Person)
	if kid == nil || later == nil || sister == nil || kid == later || kid == sister {
		t.Fatalf("kid %v, later %v, sister %v", kid, later, sister)
	}
	if got := p.Suggestions(kid, 5); len(got) != 1 || got[0].Person != later || got[0].Alike < simMaybe || got[0].Alike >= simMerge {
		t.Fatalf("suggestions for the kid = %+v", got)
	}
	// "No, they are different": not suggested again, and not merged.
	if err := e.idx.DifferentPeople(ctx, later.ID, kid.ID); err != nil {
		t.Fatal(err)
	}
	if got := e.people(t).Suggestions(e.people(t).Person(kid.ID), 5); len(got) != 0 {
		t.Errorf("suggestions after saying no = %+v", got)
	}
	// Two people with different names are not the same.
	if _, err := e.idx.NamePerson(ctx, sister.ID, "Sis"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.idx.NamePerson(ctx, later.ID, "Kim"); err != nil {
		t.Fatal(err)
	}
	p = e.people(t)
	if got := p.Suggestions(p.Person(later.ID), 5); len(got) != 0 {
		t.Errorf("suggestions for a named person = %+v", got)
	}
}

func TestVeryAlikeGroupsAreMerged(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	m := newFaceMaker()
	for i := range 6 {
		e.faces(t, fmt.Sprintf("a%d", i), m.face("a"))
	}
	if made, _, err := e.idx.GroupFaces(ctx); err != nil || made != 1 {
		t.Fatalf("made %d, %v", made, err)
	}
	// The same person with a little change: a group of its own by the
	// faces, one person by the averages.
	m.like("a with glasses", "a", 0.95)
	for i := range 6 {
		e.faces(t, fmt.Sprintf("g%d", i), m.face("a with glasses"))
	}
	if _, _, err := e.idx.GroupFaces(ctx); err != nil {
		t.Fatal(err)
	}
	if got := sizes(e.people(t)); !reflect.DeepEqual(got, []int{12}) {
		t.Errorf("people have %v faces, want one person with 12", got)
	}
}

func TestNamesInARequest(t *testing.T) {
	p := &People{Persons: []*Person{{ID: 1, Name: "Anna Lee"}, {ID: 2, Name: "Ben"}, {ID: 3, Name: "Rose", Hidden: true}, {ID: 4}}}
	names := func(q string) []string {
		who, _ := p.namedIn(q)
		out := []string{}
		for _, ps := range who {
			out = append(out, ps.Name)
		}
		return out
	}
	for q, want := range map[string][]string{
		"anna and ben at the beach": {"Anna Lee", "Ben"},
		"Anna Lee's birthday":       {"Anna Lee"},
		"a bench in the park":       {},
		"rose garden":               {}, // hidden people are not looked for
		"banana":                    {},
	} {
		if got := names(q); !reflect.DeepEqual(got, want) {
			t.Errorf("namedIn(%q) = %v, want %v", q, got, want)
		}
	}
	_, words := p.namedIn("anna and ben at the beach")
	if got := withoutWords([]string{"Anna and Ben at the beach", "photos of Anna"}, words, ""); !reflect.DeepEqual(got, []string{"at the beach"}) {
		t.Errorf("withoutWords = %q", got)
	}
	// Two people called Anna: the first name alone names neither.
	p.Persons = append(p.Persons, &Person{ID: 5, Name: "Anna Smith"})
	if got := names("anna at the beach"); len(got) != 0 {
		t.Errorf("an ambiguous first name gave %v", got)
	}
}

func TestPoorFacesDoNotLeadOn(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	m := newFaceMaker()
	for i := range 5 {
		e.faces(t, fmt.Sprintf("a%d", i), m.face("a"))
	}
	// A blurred face that is like a, and blurs that are like that one but
	// not like a: only the first is a's.
	poor := func(v []float32) FoundFace {
		return FoundFace{X: 0.1, Y: 0.1, W: 0.05, H: 0.05, Score: 0.62, Px: 28, Eyes: 0.2, Embedding: normalize(v)}
	}
	a, blur := m.base("a"), m.base("blur")
	between := make([]float32, len(a))
	for i := range between {
		between[i] = a[i] + 0.8*blur[i]
	}
	e.faces(t, "a, blurred", poor(between))
	for i := range 6 {
		e.faces(t, fmt.Sprintf("blur%d", i), poor(blur))
	}
	if made, _, err := e.idx.GroupFaces(ctx); err != nil || made != 1 {
		t.Fatalf("GroupFaces made %d, %v", made, err)
	}
	p := e.people(t)
	if got := sizes(p); !reflect.DeepEqual(got, []int{6}) || p.In("a, blurred")[0].Person == 0 || p.In("blur0")[0].Person != 0 {
		t.Errorf("people have %v faces; the blurred a: %+v, a blur: %+v", got, p.In("a, blurred")[0], p.In("blur0")[0])
	}
}

func TestPeopleInOnePictureStayApart(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	m := newFaceMaker()
	// A brother and a sister whose faces are alike enough to be taken for
	// one person, and who are in pictures together.
	m.like("sister", "brother", 0.9)
	for i := range 4 {
		e.faces(t, fmt.Sprintf("both%d", i), m.face("brother"), m.face("sister"))
		e.faces(t, fmt.Sprintf("him%d", i), m.face("brother"))
		e.faces(t, fmt.Sprintf("her%d", i), m.face("sister"))
	}
	// A face that is barely one is nobody's.
	blur := m.face("brother")
	blur.Score, blur.Eyes = 0.52, 0.05
	e.faces(t, "from behind", blur)
	if made, _, err := e.idx.GroupFaces(ctx); err != nil || made != 2 {
		t.Fatalf("GroupFaces made %d, %v", made, err)
	}
	p := e.people(t)
	if got := sizes(p); !reflect.DeepEqual(got, []int{8, 8}) || p.In("from behind")[0].Person != 0 {
		t.Fatalf("people have %v faces", got)
	}
	him, her := p.In("him0")[0].Person, p.In("her0")[0].Person
	for i := range 4 {
		if in := p.In(fmt.Sprintf("both%d", i)); in[0].Person == in[1].Person || p.In(fmt.Sprintf("him%d", i))[0].Person != him || p.In(fmt.Sprintf("her%d", i))[0].Person != her {
			t.Errorf("picture %d: the two are mixed up", i)
		}
	}
	// Nor are they suggested as one person.
	if got := p.Suggestions(p.Person(him), 5); len(got) != 0 {
		t.Errorf("suggestions = %+v", got)
	}
}

func TestBrowsePeopleReflectsOwnerEdit(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	m := newFaceMaker()
	for i := range 6 {
		e.faces(t, fmt.Sprintf("photo%d", i), m.face("a"))
	}
	if _, _, err := e.idx.GroupFaces(ctx); err != nil {
		t.Fatal(err)
	}
	b, err := NewBrowser(ctx, e.svc)
	if err != nil {
		t.Fatal(err)
	}
	read := b.ReadContext(ctx)
	before, err := e.idx.People(read)
	if err != nil || len(before.Persons) != 1 {
		t.Fatalf("initial people = %v, %v", before, err)
	}
	id := before.Persons[0].ID
	if _, err := e.idx.NamePerson(ctx, id, "Anna"); err != nil {
		t.Fatal(err)
	}
	after, err := e.idx.People(read)
	if err != nil || after.Person(id).Name != "Anna" || before.Person(id).Name != "" {
		t.Fatal("owner edit did not publish a new people view")
	}
}
