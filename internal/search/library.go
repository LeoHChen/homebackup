package search

import (
	"context"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LeoHChen/homebackup/internal/catalog"
	"github.com/LeoHChen/homebackup/internal/places"
	"github.com/LeoHChen/homebackup/internal/thumbs"
)

// The library is every photo and video on the server as one list, newest
// first: what the timeline shows. It is put together from the catalog (which
// files exist) and the index (what each file says about itself), and needs
// no model.
//
// Each picture appears once, however many copies of it there are. The video
// half of a Live Photo goes with its photo, and of a stack of similar
// pictures only the cover is a tile.

// Where an item's date comes from, best first.
const (
	DateFromFile   = "file"   // the capture time recorded in the file
	DateFromSource = "source" // what the phone or Google Photos reported
	DateFromName   = "name"   // a date in the file name
	DateFromNearby = "nearby" // the shots numbered next to it
	DateFromFolder = "folder" // a dated folder, such as 2024/2024-05
	DateFromAdded  = "added"  // when the file arrived; not a capture time
)

// Item is one picture of the library.
type Item struct {
	// File is the copy that is shown; Copies counts all of them.
	File   catalog.File
	Copies int
	// Tags are the labels from the photo index, empty until the picture is described.
	Tags []string
	// Taken is when it was taken, as the wall clock there (see Meta.Taken),
	// and DateFrom how that is known.
	Taken    time.Time
	DateFrom string
	// Meta is what the file says about itself; nil until it has been read.
	// Where the file does not say where it was taken and its Origin does,
	// the place is the Origin's.
	Meta *Meta
	// Origin is what the place the file came from knew about it (a
	// description, albums, people), or nil.
	Origin *catalog.Origin
	// ImportedFavorite includes Takeout metadata on either half of a Live Photo.
	ImportedFavorite bool
	// Place is where it was taken: a known town, or at least a country.
	// PlaceFrom says how that is known (PlaceFromFile and so on; "" when
	// it is not known), PlaceWhy what the model recognised, and PlaceSure
	// whether it recognised the place or only found it to fit the day.
	Place     *places.Place
	PlaceFrom string
	PlaceWhy  string
	PlaceSure bool
	// PlaceIdea is where the model thinks it was taken when nothing else
	// in the library supports that; the picture then has no Place.
	PlaceIdea *PlaceIdea
	// Live is the video half of a Live Photo.
	Live *catalog.File
	// Stack is set for a picture in a stack of similar ones. Tile is false
	// for those behind the stack's cover.
	Stack *StackRef
	Tile  bool
}

// Month is one month of the timeline.
type Month struct {
	// Key is "2024-05".
	Key string `json:"month"`
	// Count is how many tiles the month has.
	Count int `json:"count"`
}

// Library is the list of all pictures.
type Library struct {
	// Items holds every picture, newest first.
	Items []*Item
	// Timeline contains the unfiltered stack covers in month order.
	Timeline
	// TakeoutAlbums groups live pictures by their imported album name, newest first.
	TakeoutAlbums map[string][]*Item
	// Countries, Regions, and Towns are where the pictures were taken, each
	// list starting with the place that has the most.
	Countries, Regions, Towns []*PlaceGroup

	mapBounds               *Box
	nearbyCount, modelCount int
	groups                  map[string]*PlaceGroup
	located                 []geoPoint // the pictures that record where they were taken, newest first
	bySHA                   map[string]*Item
	byID                    map[int64]*Item
}

// Timeline indexes one collection by month in display order.
type Timeline struct {
	Months   []Month
	byMonth  map[string][]*Item
	Pictures int // includes members behind stack covers
}

func (t *Timeline) add(it *Item) {
	key := it.Taken.Format("2006-01")
	if t.byMonth == nil {
		t.byMonth = make(map[string][]*Item)
	}
	if len(t.byMonth[key]) == 0 {
		t.Months = append(t.Months, Month{Key: key})
	}
	t.byMonth[key] = append(t.byMonth[key], it)
	t.Months[len(t.Months)-1].Count++
}

// Month returns the tiles of one month, newest first.
func (t *Timeline) Month(key string) []*Item { return t.byMonth[key] }

// BySHA returns the item with the given content.
func (l *Library) BySHA(sha string) *Item { return l.bySHA[sha] }

// ByFile returns the item a file belongs to: itself, another copy of it,
// or the photo of the Live Photo it is the video of.
func (l *Library) ByFile(f catalog.File) *Item {
	if it := l.byID[f.ID]; it != nil {
		return it
	}
	return l.bySHA[f.SHA256]
}

// Tiles is how many tiles the timeline has.
func (l *Timeline) Tiles() int {
	n := 0
	for _, m := range l.Months {
		n += m.Count
	}
	return n
}

type libraryCache struct {
	mu            sync.Mutex
	seq           int64
	origins       int64
	snap          *snapshot
	lib           *Library
	files         []catalog.File
	sourceOrigins map[string]*catalog.Origin
}

// Library returns the current library. It is rebuilt when files or the
// index have changed.
func (s *Service) Library(ctx context.Context) (*Library, error) {
	if s.Engine == nil {
		return nil, nil
	}
	snap, err := s.Index.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	return s.libraryFor(ctx, snap)
}

func (s *Service) libraryFor(ctx context.Context, snap *snapshot) (*Library, error) {
	if v := s.Index.browsing(ctx); v != nil && v.owner.service == s && v.snap == snap {
		return v.library, nil
	}
	if s.Engine == nil {
		return nil, nil
	}
	c := &s.library
	c.mu.Lock()
	defer c.mu.Unlock()
	seq, err := s.Engine.Catalog.LatestSeq(ctx)
	if err != nil {
		return nil, err
	}
	stamp, err := s.Engine.Catalog.OriginsStamp(ctx)
	if err != nil {
		return nil, err
	}
	if c.lib != nil && c.seq == seq && c.snap == snap && c.origins == stamp {
		return c.lib, nil
	}
	origins := c.sourceOrigins
	if c.lib == nil || stamp != c.origins {
		origins, err = s.Engine.Catalog.Origins(ctx)
		if err != nil {
			return nil, err
		}
	}
	files := c.files
	if c.lib == nil || seq != c.seq {
		files, err = s.Engine.Catalog.LiveFiles(ctx)
		if err != nil {
			return nil, err
		}
	}
	infos, err := s.Engine.Sources(ctx)
	if err != nil {
		return nil, err
	}
	types := map[string]string{}
	for _, in := range infos {
		types[in.ID] = in.Type
	}
	c.lib, c.seq, c.snap, c.origins = buildLibrary(files, types, snap, origins, s.places.of), seq, snap, stamp
	c.files, c.sourceOrigins = files, origins
	return c.lib, nil
}

// wallClock shows an instant as the time on this computer's clock, in the
// form capture times have (see Meta.Taken).
func wallClock(t time.Time) time.Time {
	l := t.In(time.Local)
	return time.Date(l.Year(), l.Month(), l.Day(), l.Hour(), l.Minute(), l.Second(), 0, time.UTC)
}

func stemOf(name string) string {
	if i := strings.LastIndexByte(name, '.'); i > 0 {
		return name[:i]
	}
	return name
}

// buildLibrary makes the library from the live files (ordered by source and
// path), the type of each source, the index, and what the files' origins
// knew about them. where gives the place of a file that records its
// coordinates.
func buildLibrary(files []catalog.File, types map[string]string, snap *snapshot, origins map[string]*catalog.Origin, where func(*Meta) *places.Place) *Library {
	type slot struct{ source, dir, stem string }
	slotOf := func(f catalog.File) slot {
		return slot{f.Source, path.Dir(f.Path), strings.ToLower(stemOf(f.Name()))}
	}
	var media []catalog.File
	photos := map[slot]string{}
	for _, f := range files {
		kind := thumbs.Kind(f.Name())
		if kind == "" || f.SHA256 == "" || skipPath(f.Path) {
			continue
		}
		media = append(media, f)
		if kind == "photo" {
			photos[slotOf(f)] = f.SHA256
		}
	}
	lib := &Library{bySHA: map[string]*Item{}, byID: map[int64]*Item{}}
	live := map[slot]catalog.File{}
	for _, f := range media {
		if thumbs.Kind(f.Name()) == "video" && photos[slotOf(f)] != "" {
			live[slotOf(f)] = f // shown with its photo
		}
	}
	// Of several copies of a picture, the one shown is the one that is best
	// placed: with its Live Photo video beside it, or in a dated folder.
	rank := func(f catalog.File) int {
		r := 0
		if _, ok := live[slotOf(f)]; ok {
			r += 2
		}
		if _, ok := dateInFolder(f.Path); ok {
			r++
		}
		return r
	}
	for _, f := range media {
		if _, half := live[slotOf(f)]; half && thumbs.Kind(f.Name()) == "video" {
			continue
		}
		if it := lib.bySHA[f.SHA256]; it != nil {
			it.Copies++
			lib.byID[f.ID] = it
			if rank(f) > rank(it.File) {
				it.File = f
			}
			continue
		}
		it := &Item{File: f, Copies: 1, Meta: snap.metas[f.SHA256], Origin: origins[f.SHA256]}
		if it.Meta != nil && it.Meta.HasGPS {
			it.PlaceFrom = PlaceFromFile
		} else if o := it.Origin; o != nil && o.HasGPS {
			it.withPlace(o.Lat, o.Lon, PlaceFromSource, "")
		}
		if d := snap.bySHA[f.SHA256]; d != nil {
			it.Tags = d.labels.Tags
			it.Stack = d.stack
		}
		lib.bySHA[f.SHA256], lib.byID[f.ID] = it, it
		lib.Items = append(lib.Items, it)
	}
	for _, it := range lib.Items {
		if v, ok := live[slotOf(it.File)]; ok && thumbs.Kind(it.File.Name()) == "photo" {
			v := v
			it.Live = &v
			lib.byID[v.ID] = it
		}
		switch t := types[it.File.Source]; {
		case it.Meta != nil && !it.Meta.Taken.IsZero():
			it.Taken, it.DateFrom = it.Meta.Taken, DateFromFile
		case it.Origin != nil && !it.Origin.Taken.IsZero():
			it.Taken, it.DateFrom = wallClock(it.Origin.Taken), DateFromSource
		case t == "gphotos-takeout" || t == "device-upload" || t == "icloud-local":
			// These sources set the file time to when the picture was taken.
			it.Taken, it.DateFrom = wallClock(it.File.Modified), DateFromSource
		default:
			if d, ok := dateInName(it.File.Name()); ok {
				it.Taken, it.DateFrom = d, DateFromName
			}
		}
	}
	// A second backed-up copy can have its own file ID for the same motion
	// half. Opening or organizing that file acts on the paired picture too.
	for key, video := range live {
		if lib.byID[video.ID] == nil {
			lib.byID[video.ID] = lib.bySHA[photos[key]]
		}
	}
	borrowDates(lib.Items)
	for _, it := range lib.Items {
		if !it.Taken.IsZero() {
			continue
		}
		if d, ok := dateInFolder(it.File.Path); ok {
			it.Taken, it.DateFrom = d, DateFromFolder
		} else {
			it.Taken, it.DateFrom = wallClock(it.File.Modified), DateFromAdded
		}
	}
	sort.SliceStable(lib.Items, func(i, j int) bool {
		a, b := lib.Items[i], lib.Items[j]
		if !a.Taken.Equal(b.Taken) {
			return a.Taken.After(b.Taken)
		}
		return a.File.Path < b.File.Path
	})

	// Of each stack one picture is the tile: the cover when its file is
	// here, else the first there is.
	tileOf := map[string]*Item{}
	members := map[string]int{}
	for _, it := range lib.Items {
		if it.Stack == nil {
			continue
		}
		members[it.Stack.ID]++
		if cur := tileOf[it.Stack.ID]; cur == nil || (it.Stack.Cover && !cur.Stack.Cover) {
			tileOf[it.Stack.ID] = it
		}
	}
	lib.TakeoutAlbums = make(map[string][]*Item)
	for _, it := range lib.Items {
		addOrigin := func(origin *catalog.Origin) {
			if origin == nil {
				return
			}
			it.ImportedFavorite = it.ImportedFavorite || origin.Favorite
			for _, title := range origin.Albums {
				members := lib.TakeoutAlbums[title]
				if len(members) == 0 || members[len(members)-1] != it {
					lib.TakeoutAlbums[title] = append(members, it)
				}
			}
		}
		addOrigin(it.Origin)
		if it.Live != nil {
			addOrigin(origins[it.Live.SHA256])
		}

		switch {
		case it.Stack == nil:
			it.Tile = true
		case members[it.Stack.ID] < 2:
			it.Stack, it.Tile = nil, true // the others are gone
		default:
			ref := *it.Stack
			ref.Count = members[ref.ID]
			it.Stack, it.Tile = &ref, tileOf[ref.ID] == it
		}
		lib.Pictures++
		if it.Tile {
			lib.Timeline.add(it)
		}
	}
	// Pictures that do not say where they were taken: from those taken
	// around the same time, else what the model made of them.
	borrowPlaces(lib.Items)
	applyGuesses(lib.Items, snap.guesses, where)
	lib.place(where)
	return lib
}

var nameDateRE = regexp.MustCompile(`((?:19|20)\d\d)[-_.]?(0[1-9]|1[0-2])[-_.]?(0[1-9]|[12]\d|3[01])(?:[-_ T.]{0,2}(?:at )?([01]\d|2[0-3])[-_.:]?([0-5]\d)[-_.:]?([0-5]\d))?`)

// dateInName finds a date written in a file name, as phones and chat apps
// do: IMG_20240514_102233.jpg, 2024-05-14 10.22.33.png, IMG-20240514-WA0007.
func dateInName(name string) (time.Time, bool) {
	stem := stemOf(name)
	for _, m := range nameDateRE.FindAllStringSubmatchIndex(stem, -1) {
		if m[0] > 0 && isDigit(stem[m[0]-1]) {
			continue // the tail of a longer number
		}
		hasTime := m[8] >= 0
		if !hasTime && m[1] < len(stem) && isDigit(stem[m[1]]) {
			continue // the head of a longer number
		}
		n := func(i int) int { v, _ := strconv.Atoi(stem[m[2*i]:m[2*i+1]]); return v }
		t := time.Date(n(1), time.Month(n(2)), n(3), 0, 0, 0, 0, time.UTC)
		if t.Day() != n(3) || t.Year() < 1990 || t.After(time.Now().AddDate(0, 0, 2)) {
			continue // the 31st of a short month, or not a date of a picture
		}
		if hasTime {
			t = t.Add(time.Duration(n(4))*time.Hour + time.Duration(n(5))*time.Minute + time.Duration(n(6))*time.Second)
		}
		return t, true
	}
	return time.Time{}, false
}

func isDigit(b byte) bool { return b >= '0' && b <= '9' }

var (
	folderDayRE   = regexp.MustCompile(`^((?:19|20)\d\d)-(0[1-9]|1[0-2])(?:-(0[1-9]|[12]\d|3[01]))?$`)
	folderYearRE  = regexp.MustCompile(`^(?:19|20)\d\d$`)
	numberedRE    = regexp.MustCompile(`^(.*?)(\d+)$`)
	borrowWithin  = 20 // how far apart two shot numbers may be to share a date
	folderNoonish = 12 * time.Hour
)

// dateInFolder finds the date of the innermost dated folder of a path:
// "Photos/2024/2024-05/x.jpg" is from May 2024.
func dateInFolder(p string) (time.Time, bool) {
	segs := strings.Split(path.Dir(p), "/")
	for i := len(segs) - 1; i >= 0; i-- {
		if m := folderDayRE.FindStringSubmatch(segs[i]); m != nil {
			y, _ := strconv.Atoi(m[1])
			mo, _ := strconv.Atoi(m[2])
			d := 1
			if m[3] != "" {
				d, _ = strconv.Atoi(m[3])
			}
			return time.Date(y, time.Month(mo), d, 0, 0, 0, 0, time.UTC).Add(folderNoonish), true
		}
	}
	for i := len(segs) - 1; i >= 0; i-- {
		if folderYearRE.MatchString(segs[i]) {
			y, _ := strconv.Atoi(segs[i])
			return time.Date(y, 1, 1, 0, 0, 0, 0, time.UTC).Add(folderNoonish), true
		}
	}
	return time.Time{}, false
}

// borrowDates gives an undated picture the date of the nearest dated one
// numbered next to it in the same folder: IMG_0042, saved from a message,
// sits between IMG_0041 and IMG_0043 in the camera roll.
func borrowDates(items []*Item) {
	type series struct{ source, dir, prefix string }
	type shot struct {
		n  int
		it *Item
	}
	groups := map[series][]shot{}
	for _, it := range items {
		m := numberedRE.FindStringSubmatch(stemOf(it.File.Name()))
		if m == nil || len(m[2]) > 9 {
			continue
		}
		n, _ := strconv.Atoi(m[2])
		k := series{it.File.Source, path.Dir(it.File.Path), strings.ToLower(m[1])}
		groups[k] = append(groups[k], shot{n, it})
	}
	for _, g := range groups {
		sort.Slice(g, func(i, j int) bool { return g[i].n < g[j].n })
		// The nearest dated shot before and after each one.
		before := make([]int, len(g))
		last := -1
		for i, s := range g {
			before[i] = last
			if s.it.DateFrom == DateFromFile || s.it.DateFrom == DateFromSource {
				last = i
			}
		}
		next := -1
		for i := len(g) - 1; i >= 0; i-- {
			s := g[i]
			if s.it.DateFrom == DateFromFile || s.it.DateFrom == DateFromSource {
				next = i
				continue
			}
			if !s.it.Taken.IsZero() {
				continue
			}
			best := -1
			if b := before[i]; b >= 0 && s.n-g[b].n <= borrowWithin {
				best = b
			}
			if next >= 0 && g[next].n-s.n <= borrowWithin && (best < 0 || g[next].n-s.n < s.n-g[best].n) {
				best = next
			}
			if best >= 0 {
				s.it.Taken, s.it.DateFrom = g[best].it.Taken, DateFromNearby
			}
		}
	}
}
