package search

import (
	"context"
	"database/sql"
	"errors"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Grouping faces into people.
//
// Two pictures of one person give numbers that are much alike (a cosine of
// 0.5 and more for a good view of the face), two people's are not (around
// 0, up to 0.3 or 0.4 for brothers and sisters). A person is a set of
// faces that hang together by such likeness: a face with at least two
// others like it starts a group, and the groups grow along their
// neighbours. A face without company stays on its own; most of those are
// passers-by.
//
// One person is not twice in a picture. So two faces of one picture are
// never one person, and neither are two groups that have a picture in
// common: brothers and sisters look alike, and are photographed together.
//
// A group once made stays what it is. New faces join the person of the
// face they are most like, or start new people among themselves. Nothing
// the owner did is undone by it: a face they placed or removed stays, a
// person they named is never merged into another name.
//
// One person often comes out as several groups: a child at two and at
// eight, with and without glasses. Groups whose average faces are very
// much alike are merged at once; where they are only rather alike the
// owner is asked (Suggestions).

const (
	// simSame is how alike two good faces must be to count as one person.
	simSame = 0.5
	// simSameWeak is the same for a small or turned face, which the model
	// tells apart less well. Such a face joins a person, it never starts one.
	simSameWeak = 0.6
	// simMerge is how alike the average faces of two groups must be for
	// them to be merged without asking, and simMaybe for the owner to be
	// asked whether they are one person.
	simMerge = 0.7
	simMaybe = 0.42
	// minFaces is how many faces make a person.
	minFaces = 3
	// A good face: the detector is sure of it, it is large enough, and it
	// is not seen from the side.
	goodScore = 0.7
	goodPx    = 36
	goodEyes  = 0.25
	// A face that is less than this is barely one (a blur, the back of a
	// head, a face from the side) and is nobody's unless the owner says so.
	fairScore = 0.6
	fairPx    = 24
	fairEyes  = 0.15
	// neighbours is how many of the faces most like a face are kept.
	neighbours = 32
)

// Face is one face in a picture.
type Face struct {
	ID  int64
	SHA string
	// X, Y, W, and H are the box around it, as parts of the picture's
	// width and height.
	X, Y, W, H float64
	Score      float64
	Px         int
	Eyes       float64
	// Person is whose it is, 0 for nobody's. Fixed says the owner decided.
	Person int64
	Fixed  bool
}

// Good reports whether the face is seen well enough to tell whose it is.
func (f *Face) Good() bool { return f.Score >= goodScore && f.Px >= goodPx && f.Eyes >= goodEyes }

// Fair reports whether the face is seen well enough to be like a good one.
func (f *Face) Fair() bool { return f.Score >= fairScore && f.Px >= fairPx && f.Eyes >= fairEyes }

// Person is a group of faces, with the name the owner gave it.
type Person struct {
	ID     int64
	Name   string
	Hidden bool
	// Cover is the face the owner chose to stand for the person, 0 for none.
	Cover int64
	Faces []*Face

	mean []float32
}

// People is every face and person, as the pages use them.
type People struct {
	// Persons lists the people who have faces, those with the most first.
	Persons []*Person
	// Scanned is how many pictures have been looked at, and Faces how many
	// faces were found in them.
	Scanned, Faces int

	byID   map[int64]*Person
	bySHA  map[string][]*Face
	byFace map[int64]*Face
	denied map[[2]int64]bool
}

// Person returns a person by ID, or nil.
func (p *People) Person(id int64) *Person { return p.byID[id] }

// Face returns a face by ID, or nil.
func (p *People) Face(id int64) *Face { return p.byFace[id] }

// In returns the faces in a picture, from left to right.
func (p *People) In(sha string) []*Face { return p.bySHA[sha] }

// Names returns the names of the people in a picture.
func (p *People) Names(sha string) []string {
	var out []string
	for _, f := range p.bySHA[sha] {
		if ps := p.byID[f.Person]; ps != nil && ps.Name != "" && !contains(out, ps.Name) {
			out = append(out, ps.Name)
		}
	}
	return out
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

// Named finds a person by name, whatever the case.
func (p *People) Named(name string) *Person {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil
	}
	for _, ps := range p.Persons {
		if strings.EqualFold(ps.Name, name) {
			return ps
		}
	}
	return nil
}

type peopleCache struct {
	published atomic.Pointer[People]
	mu        sync.Mutex
	round     int64
	people    *People
}

// People returns the current faces and people.
func (ix *Index) People(ctx context.Context) (*People, error) {
	c := &ix.people
	if v := ix.browsing(ctx); v != nil {
		v.owner.peopleDemand.Store(true)
		if p := c.published.Load(); p != nil {
			return p, nil
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	tx, err := ix.rd.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var round int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT n FROM people_rounds WHERE id = 1), 0)`).Scan(&round); err != nil {
		return nil, err
	}
	if c.people != nil && c.round == round {
		c.published.Store(c.people)
		return c.people, nil
	}
	p := &People{byID: map[int64]*Person{}, bySHA: map[string][]*Face{}, byFace: map[int64]*Face{}, denied: map[[2]int64]bool{}}
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM face_scans WHERE ver = ?`, faceVersion).Scan(&p.Scanned); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, name, hidden, cover, mean FROM persons`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		ps := &Person{}
		var mean []byte
		if err := rows.Scan(&ps.ID, &ps.Name, &ps.Hidden, &ps.Cover, &mean); err != nil {
			rows.Close()
			return nil, err
		}
		ps.mean = decodeVec(mean)
		p.byID[ps.ID] = ps
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows, err = tx.QueryContext(ctx, `SELECT id, sha256, x, y, w, h, score, px, eyes, person, fixed FROM faces NOT INDEXED ORDER BY sha256, x, id`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		f := &Face{}
		if err := rows.Scan(&f.ID, &f.SHA, &f.X, &f.Y, &f.W, &f.H, &f.Score, &f.Px, &f.Eyes, &f.Person, &f.Fixed); err != nil {
			rows.Close()
			return nil, err
		}
		p.Faces++
		p.bySHA[f.SHA] = append(p.bySHA[f.SHA], f)
		p.byFace[f.ID] = f
		if ps := p.byID[f.Person]; ps != nil {
			ps.Faces = append(ps.Faces, f)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows, err = tx.QueryContext(ctx, `SELECT a, b FROM person_denials`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var a, b int64
		if err := rows.Scan(&a, &b); err != nil {
			rows.Close()
			return nil, err
		}
		p.denied[pairKey(a, b)] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	for _, ps := range p.byID {
		if len(ps.Faces) > 0 {
			p.Persons = append(p.Persons, ps)
		}
	}
	sort.Slice(p.Persons, func(i, j int) bool {
		a, b := p.Persons[i], p.Persons[j]
		if len(a.Faces) != len(b.Faces) {
			return len(a.Faces) > len(b.Faces)
		}
		return a.ID < b.ID
	})
	c.people, c.round = p, round
	c.published.Store(p)
	return p, nil
}

func pairKey(a, b int64) [2]int64 {
	if a > b {
		a, b = b, a
	}
	return [2]int64{a, b}
}

// Suggestion is another group of faces that may be the same person.
type Suggestion struct {
	Person *Person
	// Alike is how much the two average faces are alike, from 0 to 1.
	Alike float64
}

// Suggestions lists the people who may be the same as ps, the most alike
// first. People who are in a picture together are not: one person is not
// twice in a picture. Neither are those the owner said are different, nor
// two people with different names.
func (p *People) Suggestions(ps *Person, limit int) []Suggestion {
	if ps == nil || len(ps.mean) == 0 {
		return nil
	}
	in := map[string]bool{}
	for _, f := range ps.Faces {
		in[f.SHA] = true
	}
	var out []Suggestion
	for _, o := range p.Persons {
		if o == ps || o.Hidden || len(o.mean) != len(ps.mean) || p.denied[pairKey(ps.ID, o.ID)] {
			continue
		}
		if ps.Name != "" && o.Name != "" && !strings.EqualFold(ps.Name, o.Name) {
			continue
		}
		s := dot(ps.mean, o.mean)
		if s < simMaybe || together(o, in) {
			continue
		}
		out = append(out, Suggestion{Person: o, Alike: s})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Alike > out[j].Alike })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

// together reports whether a person has a face in one of the pictures.
func together(o *Person, pictures map[string]bool) bool {
	for _, f := range o.Faces {
		if pictures[f.SHA] {
			return true
		}
	}
	return false
}

// ----- grouping -----

type faceVec struct {
	Face
	seen bool
	vec  []float32
}

type neighbour struct {
	at  int // position in the list of faces
	sim float32
}

// GroupFaces puts the faces that have not been considered yet into people:
// into the person of the face they are most like, or into new people. It
// returns how many people it made and how many faces it added to people
// there were.
func (ix *Index) GroupFaces(ctx context.Context) (made, attached int, err error) {
	var fresh int
	if err := ix.rd.QueryRowContext(ctx, `SELECT COUNT(*) FROM faces WHERE seen = 0`).Scan(&fresh); err != nil || fresh == 0 {
		return 0, 0, err
	}
	rows, err := ix.rd.QueryContext(ctx, `SELECT id, sha256, score, px, eyes, person, fixed, seen, emb FROM faces ORDER BY id`)
	if err != nil {
		return 0, 0, err
	}
	var faces []*faceVec
	for rows.Next() {
		f := &faceVec{}
		var emb []byte
		if err := rows.Scan(&f.ID, &f.SHA, &f.Score, &f.Px, &f.Eyes, &f.Person, &f.Fixed, &f.seen, &emb); err != nil {
			rows.Close()
			return 0, 0, err
		}
		if f.vec = decodeVec(emb); len(f.vec) == 0 {
			continue
		}
		faces = append(faces, f)
	}
	if err := rows.Close(); err != nil {
		return 0, 0, err
	}
	denied := map[[2]int64]bool{} // face, person
	rows, err = ix.rd.QueryContext(ctx, `SELECT face, person FROM face_denials`)
	if err != nil {
		return 0, 0, err
	}
	for rows.Next() {
		var k [2]int64
		if err := rows.Scan(&k[0], &k[1]); err != nil {
			rows.Close()
			return 0, 0, err
		}
		denied[k] = true
	}
	if err := rows.Close(); err != nil {
		return 0, 0, err
	}
	named, apart, err := ix.personFacts(ctx)
	if err != nil {
		return 0, 0, err
	}

	was := make([]int64, len(faces)) // whose each face was before
	for i, f := range faces {
		was[i] = f.Person
	}
	// groups gives each face its person: an ID there is, or a negative
	// number for a person to be made.
	groups := groupFaces(faces, denied)
	mergeAlike(faces, groups, named, apart)

	tx, err := ix.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback()
	ids := map[int64]int64{} // made-up number -> the person's ID
	now := time.Now().Unix()
	changed := map[int64]bool{}
	for i, f := range faces {
		g := groups[i]
		if g < 0 {
			id, ok := ids[g]
			if !ok {
				res, err := tx.ExecContext(ctx, `INSERT INTO persons (created_at) VALUES (?)`, now)
				if err != nil {
					return 0, 0, err
				}
				if id, err = res.LastInsertId(); err != nil {
					return 0, 0, err
				}
				ids[g] = id
				made++
			}
			g = id
		}
		if g != was[i] {
			if _, err := tx.ExecContext(ctx, `UPDATE faces SET person = ?, seen = 1 WHERE id = ?`, g, f.ID); err != nil {
				return 0, 0, err
			}
			changed[g], changed[was[i]] = true, true
			if was[i] == 0 && groups[i] > 0 {
				attached++
			}
		} else if !f.seen {
			if _, err := tx.ExecContext(ctx, `UPDATE faces SET seen = 1 WHERE id = ?`, f.ID); err != nil {
				return 0, 0, err
			}
		}
		f.Person = g
	}
	delete(changed, 0)
	if err := refreshMeans(ctx, tx, changed); err != nil {
		return 0, 0, err
	}
	if err := publishPeople(ctx, tx); err != nil {
		return 0, 0, err
	}
	return made, attached, tx.Commit()
}

// personFacts returns the names of the people who have one, and the pairs
// the owner said are different people.
func (ix *Index) personFacts(ctx context.Context) (named map[int64]string, apart map[[2]int64]bool, err error) {
	named, apart = map[int64]string{}, map[[2]int64]bool{}
	rows, err := ix.rd.QueryContext(ctx, `SELECT id, name FROM persons WHERE name <> ''`)
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var id int64
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			rows.Close()
			return nil, nil, err
		}
		named[id] = strings.ToLower(name)
	}
	if err := rows.Close(); err != nil {
		return nil, nil, err
	}
	rows, err = ix.rd.QueryContext(ctx, `SELECT a, b FROM person_denials`)
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var a, b int64
		if err := rows.Scan(&a, &b); err != nil {
			rows.Close()
			return nil, nil, err
		}
		apart[pairKey(a, b)] = true
	}
	return named, apart, rows.Close()
}

// groupFaces returns the person of every face: the one it has, the one it
// joins, a negative number for a new person, or 0 for none.
func groupFaces(faces []*faceVec, denied map[[2]int64]bool) []int64 {
	n := len(faces)
	person := make([]int64, n)
	var fresh []int
	for i, f := range faces {
		person[i] = f.Person
		if !f.seen && !f.Fixed && f.Person == 0 && f.Fair() {
			fresh = append(fresh, i)
		}
	}
	if len(fresh) == 0 {
		return person
	}
	// For each new face, the faces most like it. A face is not like another
	// in the same picture, and not like one the owner said is nobody's.
	near := make([][]neighbour, n)
	company := make([]int, n) // good faces without a person that are like it
	var wg sync.WaitGroup
	work := make(chan int)
	for w := 0; w < max(1, runtime.NumCPU()-1); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range work {
				f := faces[i]
				var top []neighbour
				for j, o := range faces {
					if j == i || o.SHA == f.SHA || (o.Fixed && o.Person == 0) || len(o.vec) != len(f.vec) {
						continue
					}
					s := float32(dot(f.vec, o.vec))
					if s < simSame {
						continue
					}
					if o.Person == 0 && o.Good() {
						company[i]++
					}
					if len(top) < neighbours || s > top[len(top)-1].sim {
						k := sort.Search(len(top), func(k int) bool { return top[k].sim < s })
						if len(top) < neighbours {
							top = append(top, neighbour{})
						}
						copy(top[k+1:], top[k:])
						top[k] = neighbour{at: j, sim: s}
					}
				}
				near[i] = top
			}
		}()
	}
	for _, i := range fresh {
		work <- i
	}
	close(work)
	wg.Wait()

	// One person is not twice in a picture: a face does not join a person
	// who has a face there already.
	type inPicture struct {
		sha    string
		person int64
	}
	there := map[inPicture]bool{}
	for i, f := range faces {
		if person[i] != 0 {
			there[inPicture{f.SHA, person[i]}] = true
		}
	}
	need := func(f *faceVec) float32 {
		if f.Good() {
			return simSame
		}
		return simSameWeak
	}
	// join gives new faces the person of the good face they are most like,
	// and goes on until no face finds one: a face may be like one that has
	// only just joined. Poor faces lead nowhere: blurs, backs of heads, and
	// faces from the side are all alike to the model, and a person that
	// grew along them would collect every one of them.
	join := func() {
		for again := true; again; {
			again = false
			for _, i := range fresh {
				if person[i] != 0 {
					continue
				}
				f := faces[i]
				for _, nb := range near[i] {
					p := person[nb.at]
					if p == 0 || !faces[nb.at].Good() || nb.sim < need(f) || (p > 0 && denied[[2]int64{f.ID, p}]) || there[inPicture{f.SHA, p}] {
						continue
					}
					person[i], again = p, true
					there[inPicture{f.SHA, p}] = true
					break
				}
			}
		}
	}
	join()

	// New people: a good face with enough company is the heart of a group,
	// and hearts that are alike are one group.
	heart := make([]bool, n)
	parent := make([]int, n)
	for i := range parent {
		parent[i] = i
	}
	var find func(int) int
	find = func(i int) int {
		for parent[i] != i {
			parent[i] = parent[parent[i]]
			i = parent[i]
		}
		return i
	}
	for _, i := range fresh {
		heart[i] = person[i] == 0 && faces[i].Good() && company[i] >= minFaces-1
	}
	// The hearts most alike come together first. Two groups that have a
	// picture in common are two people and stay apart, however alike some
	// of their faces are.
	type link struct {
		a, b int
		sim  float32
	}
	var links []link
	pictures := map[int]map[string]bool{}
	for _, i := range fresh {
		if !heart[i] {
			continue
		}
		pictures[i] = map[string]bool{faces[i].SHA: true}
		for _, nb := range near[i] {
			if heart[nb.at] {
				links = append(links, link{i, nb.at, nb.sim})
			}
		}
	}
	sort.SliceStable(links, func(i, j int) bool { return links[i].sim > links[j].sim })
	for _, l := range links {
		a, b := find(l.a), find(l.b)
		if a == b {
			continue
		}
		if len(pictures[a]) < len(pictures[b]) {
			a, b = b, a
		}
		if shares(pictures[a], pictures[b]) {
			continue
		}
		for sha := range pictures[b] {
			pictures[a][sha] = true
		}
		delete(pictures, b)
		parent[b] = a
	}
	for _, i := range fresh {
		if heart[i] {
			person[i] = -int64(find(i)) - 1
			there[inPicture{faces[i].SHA, person[i]}] = true
		}
	}
	// Faces considered before that had too little company then may have it
	// now: they join the heart they are like.
	for _, i := range fresh {
		if !heart[i] {
			continue
		}
		for _, nb := range near[i] {
			o := faces[nb.at]
			if o.seen && person[nb.at] == 0 && !o.Fixed && nb.sim >= need(o) && !there[inPicture{o.SHA, person[i]}] {
				person[nb.at] = person[i]
				there[inPicture{o.SHA, person[i]}] = true
			}
		}
	}
	join()
	return person
}

// meansOf returns the average face of every person: of the good faces
// where a person has any.
func meansOf(faces []*faceVec, person []int64) map[int64][]float32 {
	type acc struct {
		good, all []float32
		ng, na    int
	}
	sums := map[int64]*acc{}
	for i, f := range faces {
		p := person[i]
		if p == 0 {
			continue
		}
		a := sums[p]
		if a == nil {
			a = &acc{good: make([]float32, len(f.vec)), all: make([]float32, len(f.vec))}
			sums[p] = a
		}
		if len(f.vec) != len(a.all) {
			continue
		}
		for k, v := range f.vec {
			a.all[k] += v
		}
		a.na++
		if f.Good() {
			for k, v := range f.vec {
				a.good[k] += v
			}
			a.ng++
		}
	}
	out := map[int64][]float32{}
	for p, a := range sums {
		if a.ng > 0 {
			out[p] = normalize(a.good)
		} else {
			out[p] = normalize(a.all)
		}
	}
	return out
}

// mergeAlike merges people whose average faces are very much alike, and
// changes person accordingly. A person made in this run may join any
// other; two people who were there before are left as they are, as are
// two with different names, two the owner said are different, and two who
// are in a picture together. The person who was there before stays, so
// only people made in this run go away.
func mergeAlike(faces []*faceVec, person []int64, named map[int64]string, apart map[[2]int64]bool) {
	for {
		means := meansOf(faces, person)
		count := map[int64]int{}
		in := map[int64]map[string]bool{}
		for i, f := range faces {
			p := person[i]
			if p == 0 {
				continue
			}
			count[p]++
			if in[p] == nil {
				in[p] = map[string]bool{}
			}
			in[p][f.SHA] = true
		}
		ids := make([]int64, 0, len(means))
		for p := range means {
			ids = append(ids, p)
		}
		sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
		var a, b int64
		best := float64(simMerge)
		for i, p := range ids {
			for _, q := range ids[i+1:] {
				if p > 0 && q > 0 {
					continue // both were there before this run
				}
				if apart[pairKey(p, q)] || (named[p] != "" && named[q] != "" && named[p] != named[q]) {
					continue
				}
				s := dot(means[p], means[q])
				if s < best || shares(in[p], in[q]) {
					continue
				}
				a, b, best = p, q, s
			}
		}
		if a == 0 {
			return
		}
		// The one that was there before stays; of two new ones, the larger.
		into, from := a, b
		if (from > 0 && into < 0) || (into < 0 && from < 0 && count[from] > count[into]) {
			into, from = from, into
		}
		for i := range person {
			if person[i] == from {
				person[i] = into
			}
		}
	}
}

func shares(a, b map[string]bool) bool {
	if len(a) > len(b) {
		a, b = b, a
	}
	for k := range a {
		if b[k] {
			return true
		}
	}
	return false
}

// ----- what the owner does -----

type execer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// ErrNoPerson means the person or face asked for is not there.
var ErrNoPerson = errors.New("no such person or face")

// refreshMeans stores the average face of the given people anew, and
// removes those who have no face left.
func refreshMeans(ctx context.Context, tx execer, ids map[int64]bool) error {
	for id := range ids {
		if id <= 0 {
			continue
		}
		rows, err := tx.QueryContext(ctx, `SELECT score, px, eyes, emb FROM faces WHERE person = ?`, id)
		if err != nil {
			return err
		}
		var faces []*faceVec
		for rows.Next() {
			f := &faceVec{}
			var emb []byte
			if err := rows.Scan(&f.Score, &f.Px, &f.Eyes, &emb); err != nil {
				rows.Close()
				return err
			}
			if f.vec = decodeVec(emb); len(f.vec) > 0 {
				faces = append(faces, f)
			}
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if len(faces) == 0 {
			for _, q := range []string{`DELETE FROM persons WHERE id = ?`, `DELETE FROM face_denials WHERE person = ?`, `DELETE FROM person_denials WHERE a = ?1 OR b = ?1`} {
				if _, err := tx.ExecContext(ctx, q, id); err != nil {
					return err
				}
			}
			continue
		}
		person := make([]int64, len(faces))
		for i := range person {
			person[i] = id
		}
		if _, err := tx.ExecContext(ctx, `UPDATE persons SET mean = ? WHERE id = ?`, encodeVec(meansOf(faces, person)[id]), id); err != nil {
			return err
		}
	}
	return nil
}

// foldPerson moves everything of one person to another and removes the
// first. The name and the cover of the one that stays win.
func foldPerson(ctx context.Context, tx execer, from, into int64) error {
	for _, q := range []string{
		`UPDATE faces SET person = ?2 WHERE person = ?1`,
		`UPDATE persons SET name = (SELECT name FROM persons WHERE id = ?1) WHERE id = ?2 AND name = ''`,
		`UPDATE persons SET cover = (SELECT cover FROM persons WHERE id = ?1) WHERE id = ?2 AND cover = 0`,
		`INSERT OR IGNORE INTO face_denials (face, person) SELECT face, ?2 FROM face_denials WHERE person = ?1`,
		`DELETE FROM face_denials WHERE person = ?1`,
		`INSERT OR IGNORE INTO person_denials (a, b) SELECT MIN(?2, CASE WHEN a = ?1 THEN b ELSE a END), MAX(?2, CASE WHEN a = ?1 THEN b ELSE a END) FROM person_denials WHERE (a = ?1 OR b = ?1) AND a <> ?2 AND b <> ?2`,
		`DELETE FROM person_denials WHERE a = ?1 OR b = ?1`,
		`DELETE FROM persons WHERE id = ?1`,
	} {
		if _, err := tx.ExecContext(ctx, q, from, into); err != nil {
			return err
		}
	}
	return nil
}

func (ix *Index) hasPerson(ctx context.Context, tx execer, id int64) error {
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM persons WHERE id = ?`, id).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return ErrNoPerson
	}
	return nil
}

// change runs fn in a transaction and makes the result count.
func (ix *Index) change(ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := ix.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	if err := publishPeople(ctx, tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	// A previously started reader must finish publishing before the
	// completed owner edit invalidates its view.
	ix.people.mu.Lock()
	ix.people.published.Store(nil)
	ix.people.mu.Unlock()
	return nil
}

// NamePerson gives a person a name. When another person has that name
// already the two are the same: they are merged and the ID of the one
// that stays is returned.
func (ix *Index) NamePerson(ctx context.Context, id int64, name string) (int64, error) {
	name = strings.Join(strings.Fields(name), " ")
	stays := id
	err := ix.change(ctx, func(tx *sql.Tx) error {
		if err := ix.hasPerson(ctx, tx, id); err != nil {
			return err
		}
		if name != "" {
			var other int64
			err := tx.QueryRowContext(ctx, `SELECT id FROM persons WHERE id <> ? AND name = ? COLLATE NOCASE ORDER BY id LIMIT 1`, id, name).Scan(&other)
			if err == nil {
				if err := foldPerson(ctx, tx, id, other); err != nil {
					return err
				}
				stays = other
				// The two are one person now, whatever was said before.
				return refreshMeans(ctx, tx, map[int64]bool{other: true})
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `UPDATE persons SET name = ? WHERE id = ?`, name, id)
		return err
	})
	return stays, err
}

// MergePeople makes the people in from part of into.
func (ix *Index) MergePeople(ctx context.Context, into int64, from []int64) error {
	return ix.change(ctx, func(tx *sql.Tx) error {
		if err := ix.hasPerson(ctx, tx, into); err != nil {
			return err
		}
		for _, id := range from {
			if id == into {
				continue
			}
			if err := ix.hasPerson(ctx, tx, id); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM person_denials WHERE (a = ?1 AND b = ?2) OR (a = ?2 AND b = ?1)`, id, into); err != nil {
				return err
			}
			if err := foldPerson(ctx, tx, id, into); err != nil {
				return err
			}
		}
		return refreshMeans(ctx, tx, map[int64]bool{into: true})
	})
}

// SetPerson hides or shows a person, or chooses the face that stands for
// them; nil leaves a setting as it is.
func (ix *Index) SetPerson(ctx context.Context, id int64, hidden *bool, cover *int64) error {
	return ix.change(ctx, func(tx *sql.Tx) error {
		if err := ix.hasPerson(ctx, tx, id); err != nil {
			return err
		}
		if hidden != nil {
			if _, err := tx.ExecContext(ctx, `UPDATE persons SET hidden = ? WHERE id = ?`, *hidden, id); err != nil {
				return err
			}
		}
		if cover != nil {
			var n int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM faces WHERE id = ? AND person = ?`, *cover, id).Scan(&n); err != nil {
				return err
			}
			if n == 0 {
				return ErrNoPerson
			}
			if _, err := tx.ExecContext(ctx, `UPDATE persons SET cover = ? WHERE id = ?`, *cover, id); err != nil {
				return err
			}
		}
		return nil
	})
}

// DifferentPeople records that two people are not the same, so that the
// owner is not asked about them again and they are never merged.
func (ix *Index) DifferentPeople(ctx context.Context, a, b int64) error {
	if a == b {
		return ErrNoPerson
	}
	k := pairKey(a, b)
	return ix.change(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO person_denials (a, b) VALUES (?, ?)`, k[0], k[1])
		return err
	})
}

// MoveFaces says whose the given faces are: a person's (to > 0), a new
// person's (to < 0), or nobody's (to = 0). The faces stay where the owner
// put them, and are not put back where they were taken from. It returns
// the person they went to.
func (ix *Index) MoveFaces(ctx context.Context, faces []int64, to int64) (int64, error) {
	err := ix.change(ctx, func(tx *sql.Tx) error {
		if to > 0 {
			if err := ix.hasPerson(ctx, tx, to); err != nil {
				return err
			}
		}
		touched := map[int64]bool{}
		for _, id := range faces {
			var was int64
			err := tx.QueryRowContext(ctx, `SELECT person FROM faces WHERE id = ?`, id).Scan(&was)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNoPerson
			}
			if err != nil {
				return err
			}
			if to < 0 {
				res, err := tx.ExecContext(ctx, `INSERT INTO persons (created_at) VALUES (?)`, time.Now().Unix())
				if err != nil {
					return err
				}
				if to, err = res.LastInsertId(); err != nil {
					return err
				}
			}
			if was == to {
				continue
			}
			if was != 0 {
				if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO face_denials (face, person) VALUES (?, ?)`, id, was); err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, `UPDATE persons SET cover = 0 WHERE id = ? AND cover = ?`, was, id); err != nil {
					return err
				}
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM face_denials WHERE face = ? AND person = ?`, id, to); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE faces SET person = ?, fixed = 1, seen = 1 WHERE id = ?`, to, id); err != nil {
				return err
			}
			touched[was], touched[to] = true, true
		}
		return refreshMeans(ctx, tx, touched)
	})
	return to, err
}

// ----- names in a search -----

// namedIn finds the people a request names: by the whole name, or by its
// first word when no other person's name starts with it. It returns them
// with the words that named them.
func (p *People) namedIn(q string) (who []*Person, words map[string]bool) {
	words = map[string]bool{}
	asked := wordsOf(q)
	has := func(name []string) bool {
		for i := 0; len(name) > 0 && i+len(name) <= len(asked); i++ {
			same := true
			for j, w := range name {
				same = same && asked[i+j] == w
			}
			if same {
				return true
			}
		}
		return false
	}
	firsts := map[string]int{}
	for _, ps := range p.Persons {
		if n := wordsOf(ps.Name); len(n) > 0 && !ps.Hidden {
			firsts[n[0]]++
		}
	}
	for _, ps := range p.Persons {
		name := wordsOf(ps.Name)
		if len(name) == 0 || ps.Hidden {
			continue
		}
		switch {
		case has(name):
		case len(name) > 1 && firsts[name[0]] == 1 && len(name[0]) > 1 && has(name[:1]):
			name = name[:1]
		default:
			continue
		}
		who = append(who, ps)
		for _, w := range name {
			words[w] = true
		}
	}
	return who, words
}

// withoutWords takes words out of the queries of a search and drops a
// query that says nothing else.
func withoutWords(queries []string, words map[string]bool, camera string) []string {
	var out []string
	for _, q := range queries {
		var keep []string
		for _, f := range strings.Fields(q) {
			if w := wordsOf(f); len(w) == 1 && words[w[0]] {
				continue
			}
			keep = append(keep, f)
		}
		// "Anna and Ben", "with Anna": what joined the names goes with them.
		for len(keep) > 0 && joiners[strings.ToLower(keep[len(keep)-1])] {
			keep = keep[:len(keep)-1]
		}
		for len(keep) > 0 && joiners[strings.ToLower(keep[0])] {
			keep = keep[1:]
		}
		q = strings.Trim(strings.Join(keep, " "), " ,")
		if q != "" && !saysNothing(q, camera, "and with of photos pictures photo picture") {
			out = append(out, q)
		}
	}
	return out
}

var joiners = map[string]bool{"and": true, "with": true, "of": true, "&": true, ",": true}
