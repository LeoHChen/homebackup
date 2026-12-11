package search

import (
	"context"
	"sort"
	"time"

	"github.com/LeoHChen/homebackup/internal/places"
)

// Summary is the library in numbers: how much there is, when and where it
// was taken, and with what.
type Summary struct {
	// Pictures is how many there are, each counted once however many
	// copies it has: Photos and Videos. Live is how many of the photos are
	// Live Photos, Stacks how many groups of similar pictures there are.
	Pictures, Photos, Videos, Live, Stacks int
	// Bytes is their size on disk, VideoTime how long the videos run.
	Bytes     int64
	VideoTime time.Duration
	// First and Last are when the oldest and the newest were taken, among
	// those that say; Dated is how many do, and Days on how many different
	// days they were taken.
	First, Last time.Time
	Dated, Days int
	// Years has every year from the first to the last, Months every month
	// that has pictures, oldest first.
	Years  []YearCount
	Months []Month
	// Weekdays counts by day of the week, Monday first; Hours by hour of
	// the day, for pictures whose file records the time.
	Weekdays [7]int
	Hours    [24]int
	// Busiest are the days with the most pictures.
	Busiest []DayCount
	// Streak is the longest run of days in a row with pictures.
	Streak Streak
	// Cameras are the cameras used, the most used first.
	Cameras []NameCount
	// Kinds counts what the pictures are: "photo", "screenshot",
	// "document", "other", and "" for those not described yet.
	Kinds map[string]int
	// Located is how many pictures have a place, Guessed how many of
	// those have it by a guess.
	Located, Guessed int
	// Countries, Regions, and Towns are how many of each there are
	// pictures from; TopCountries and TopTowns those with the most.
	Countries, Regions, Towns int
	TopCountries, TopTowns    []*PlaceGroup
	// Home is the town with the most pictures, Farthest the town farthest
	// from it and FarthestKm how far that is.
	Home, Farthest *PlaceGroup
	FarthestKm     float64
}

// YearCount is the pictures of one year.
type YearCount struct {
	Year           int
	Photos, Videos int
}

// DayCount is the pictures of one day.
type DayCount struct {
	// Day is "2024-05-14".
	Day   string
	Count int
	// Place is where most of them were taken, if known.
	Place string
}

// Streak is a run of days in a row.
type Streak struct {
	Days     int
	From, To string
}

// NameCount is a name with how many pictures it stands for.
type NameCount struct {
	Name  string
	Count int
}

// Summary returns the library in numbers.
func (s *Service) Summary(ctx context.Context) (*Summary, error) {
	if v := s.Index.browsing(ctx); v != nil && v.owner.service == s {
		return v.summary(), nil
	}
	snap, err := s.Index.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	lib, err := s.libraryFor(ctx, snap)
	if err != nil || lib == nil {
		return nil, err
	}
	return lib.summary(snap), nil
}

func (l *Library) summary(snap *snapshot) *Summary {
	s := &Summary{Kinds: map[string]int{}, Months: make([]Month, 0, len(l.Months))}
	years := map[int]*YearCount{}
	months := map[string]int{}
	type day struct {
		n      int
		places map[string]int
	}
	days := map[string]*day{}
	cameras := map[string]int{}
	stacks := map[string]bool{}
	for _, it := range l.Items {
		s.Pictures++
		video := it.Meta != nil && it.Meta.Video
		if video {
			s.Videos++
			s.VideoTime += it.Meta.Duration
		} else {
			s.Photos++
		}
		if it.Live != nil {
			s.Live++
			s.Bytes += it.Live.Size
		}
		s.Bytes += it.File.Size
		if it.Stack != nil {
			stacks[it.Stack.ID] = true
		}
		if d := snap.bySHA[it.File.SHA256]; d != nil {
			s.Kinds[d.labels.Kind]++
		} else {
			s.Kinds[""]++
		}
		if it.Meta != nil {
			if name := CameraName(it.Meta.Make, it.Meta.Model); name != "" {
				cameras[name]++
			}
		}
		if it.Place != nil {
			s.Located++
			if it.PlaceFrom == PlaceFromNearby || it.PlaceFrom == PlaceFromModel {
				s.Guessed++
			}
		}
		if it.DateFrom == DateFromAdded || it.Taken.IsZero() {
			continue
		}
		s.Dated++
		t := it.Taken
		if s.First.IsZero() || t.Before(s.First) {
			s.First = t
		}
		if t.After(s.Last) {
			s.Last = t
		}
		y := years[t.Year()]
		if y == nil {
			y = &YearCount{Year: t.Year()}
			years[t.Year()] = y
		}
		if video {
			y.Videos++
		} else {
			y.Photos++
		}
		months[t.Format("2006-01")]++
		s.Weekdays[(int(t.Weekday())+6)%7]++
		if it.DateFrom == DateFromFile || it.DateFrom == DateFromSource {
			s.Hours[t.Hour()]++
		}
		key := t.Format("2006-01-02")
		d := days[key]
		if d == nil {
			d = &day{places: map[string]int{}}
			days[key] = d
		}
		d.n++
		if it.Place != nil {
			d.places[PlaceLabel(it.Place)]++
		}
	}
	s.Stacks = len(stacks)
	s.Days = len(days)
	if !s.First.IsZero() {
		for y := s.First.Year(); y <= s.Last.Year(); y++ {
			if c := years[y]; c != nil {
				s.Years = append(s.Years, *c)
			} else {
				s.Years = append(s.Years, YearCount{Year: y})
			}
		}
	}
	for k, n := range months {
		s.Months = append(s.Months, Month{Key: k, Count: n})
	}
	sort.Slice(s.Months, func(i, j int) bool { return s.Months[i].Key < s.Months[j].Key })

	keys := make([]string, 0, len(days))
	for k := range days {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	// The longest run of days in a row.
	var run Streak
	var prev time.Time
	for _, k := range keys {
		t, _ := time.Parse("2006-01-02", k)
		if run.Days > 0 && t.Sub(prev) == 24*time.Hour {
			run.Days, run.To = run.Days+1, k
		} else {
			run = Streak{Days: 1, From: k, To: k}
		}
		if run.Days > s.Streak.Days {
			s.Streak = run
		}
		prev = t
	}
	sort.SliceStable(keys, func(i, j int) bool { return days[keys[i]].n > days[keys[j]].n })
	for _, k := range keys[:min(len(keys), 5)] {
		d := days[k]
		dc := DayCount{Day: k, Count: d.n}
		best := 0
		for label, n := range d.places {
			if n > best || (n == best && label < dc.Place) {
				dc.Place, best = label, n
			}
		}
		s.Busiest = append(s.Busiest, dc)
	}
	for name, n := range cameras {
		s.Cameras = append(s.Cameras, NameCount{Name: name, Count: n})
	}
	sort.Slice(s.Cameras, func(i, j int) bool {
		a, b := s.Cameras[i], s.Cameras[j]
		return a.Count > b.Count || (a.Count == b.Count && a.Name < b.Name)
	})

	s.Countries, s.Regions, s.Towns = len(l.Countries), len(l.Regions), len(l.Towns)
	s.TopCountries = l.Countries[:min(len(l.Countries), 12)]
	s.TopTowns = l.Towns[:min(len(l.Towns), 12)]
	if len(l.Towns) > 0 {
		s.Home = l.Towns[0]
		for _, t := range l.Towns[1:] {
			if km := places.Km(s.Home.Lat, s.Home.Lon, t.Lat, t.Lon); km > s.FarthestKm {
				s.Farthest, s.FarthestKm = t, km
			}
		}
	}
	return s
}
