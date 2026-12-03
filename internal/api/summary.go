package api

import (
	"net/http"

	"github.com/LeoHChen/homebackup/internal/search"
)

// CountJSON is a name with a number.
type CountJSON struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// SummaryJSON is the library in numbers, for the Summary page.
type SummaryJSON struct {
	Pictures int `json:"pictures"`
	Photos   int `json:"photos"`
	Videos   int `json:"videos"`
	// Live is how many of the photos are Live Photos; Stacks how many
	// groups of similar pictures there are.
	Live   int   `json:"live"`
	Stacks int   `json:"stacks"`
	Bytes  int64 `json:"bytes"`
	// VideoSeconds is how long all videos run together.
	VideoSeconds float64 `json:"videoSeconds"`
	// First and Last are when the oldest and the newest picture were
	// taken ("2024-05-14T10:22:33"); Dated is how many pictures say when
	// they were taken, and Days on how many different days that was.
	First string `json:"first,omitempty"`
	Last  string `json:"last,omitempty"`
	Dated int    `json:"dated"`
	Days  int    `json:"days"`
	// Years has every year from the first to the last; Months every month
	// with pictures ("2024-05"), oldest first.
	Years  []YearJSON  `json:"years"`
	Months []CountJSON `json:"months"`
	// Weekdays counts by day of the week, Monday first; Hours by hour of
	// the day.
	Weekdays [7]int  `json:"weekdays"`
	Hours    [24]int `json:"hours"`
	// Busiest are the days with the most pictures; Streak the longest run
	// of days in a row with pictures.
	Busiest []DayJSON `json:"busiest"`
	Streak  struct {
		Days int    `json:"days"`
		From string `json:"from,omitempty"`
		To   string `json:"to,omitempty"`
	} `json:"streak"`
	Cameras []CountJSON `json:"cameras"`
	// Kinds counts what the pictures are: "photo", "screenshot",
	// "document", "other", and "" for those not described yet.
	Kinds map[string]int `json:"kinds"`
	// Tags are the things seen most often in the pictures.
	Tags []search.TagCount `json:"tags"`
	// Located is how many pictures have a place, Guessed how many of
	// those by a guess.
	Located   int `json:"located"`
	Guessed   int `json:"guessed"`
	Countries int `json:"countries"`
	Regions   int `json:"regions"`
	Towns     int `json:"towns"`
	// TopCountries and TopTowns are the places with the most pictures;
	// Home is the town with the most of all, and Farthest the town
	// farthest from it, FarthestKm away.
	TopCountries []PlaceGroupJSON `json:"topCountries"`
	TopTowns     []PlaceGroupJSON `json:"topTowns"`
	Home         *PlaceGroupJSON  `json:"home,omitempty"`
	Farthest     *PlaceGroupJSON  `json:"farthest,omitempty"`
	FarthestKm   float64          `json:"farthestKm,omitempty"`
	// People are the people in the most pictures, and PeopleCount how
	// many people there are: those with a name, and those without one who
	// are in five pictures or more.
	People      []*PersonJSON `json:"people"`
	PeopleCount int           `json:"peopleCount"`
}

// YearJSON is the pictures of one year.
type YearJSON struct {
	Year   int `json:"year"`
	Photos int `json:"photos"`
	Videos int `json:"videos"`
}

// DayJSON is the pictures of one day.
type DayJSON struct {
	Day   string `json:"day"`
	Count int    `json:"count"`
	Place string `json:"place,omitempty"`
}

func (s *Server) summaryRoutes(mux *http.ServeMux) {
	mux.Handle("GET /api/v1/summary", s.auth(s.withPhotoIndex(s.summary)))
}

// summary serves GET /summary: the library in numbers.
func (s *Server) summary(w http.ResponseWriter, r *http.Request) {
	lib, ok := s.library(w, r)
	if !ok {
		return
	}
	photos := s.photoSearch().Service
	sm, err := photos.Summary(r.Context())
	if err != nil || sm == nil {
		s.internalError(w, err)
		return
	}
	out := SummaryJSON{
		Pictures: sm.Pictures, Photos: sm.Photos, Videos: sm.Videos, Live: sm.Live, Stacks: sm.Stacks,
		Bytes: sm.Bytes, VideoSeconds: sm.VideoTime.Seconds(), Dated: sm.Dated, Days: sm.Days,
		Weekdays: sm.Weekdays, Hours: sm.Hours, Kinds: sm.Kinds,
		Located: sm.Located, Guessed: sm.Guessed, Countries: sm.Countries, Regions: sm.Regions, Towns: sm.Towns,
		Years: []YearJSON{}, Months: []CountJSON{}, Busiest: []DayJSON{}, Cameras: []CountJSON{},
		TopCountries: []PlaceGroupJSON{}, TopTowns: []PlaceGroupJSON{}, People: []*PersonJSON{}, Tags: []search.TagCount{},
		FarthestKm: sm.FarthestKm,
	}
	if !sm.First.IsZero() {
		out.First, out.Last = sm.First.Format(wallTime), sm.Last.Format(wallTime)
	}
	for _, y := range sm.Years {
		out.Years = append(out.Years, YearJSON{Year: y.Year, Photos: y.Photos, Videos: y.Videos})
	}
	for _, m := range sm.Months {
		out.Months = append(out.Months, CountJSON{Name: m.Key, Count: m.Count})
	}
	for _, d := range sm.Busiest {
		out.Busiest = append(out.Busiest, DayJSON{Day: d.Day, Count: d.Count, Place: d.Place})
	}
	out.Streak.Days, out.Streak.From, out.Streak.To = sm.Streak.Days, sm.Streak.From, sm.Streak.To
	for _, c := range sm.Cameras[:min(len(sm.Cameras), 10)] {
		out.Cameras = append(out.Cameras, CountJSON{Name: c.Name, Count: c.Count})
	}
	for _, g := range sm.TopCountries {
		out.TopCountries = append(out.TopCountries, placeGroupJSON(g))
	}
	for _, g := range sm.TopTowns {
		out.TopTowns = append(out.TopTowns, placeGroupJSON(g))
	}
	if sm.Home != nil {
		j := placeGroupJSON(sm.Home)
		out.Home = &j
	}
	if sm.Farthest != nil {
		j := placeGroupJSON(sm.Farthest)
		out.Farthest = &j
	}
	if tags, err := photos.Index.TopTags(r.Context(), 40); err == nil && tags != nil {
		out.Tags = tags
	}
	if p, err := photos.Index.People(r.Context()); err == nil {
		for _, ps := range p.Persons {
			if ps.Hidden {
				continue
			}
			// A group nobody named that is in only a few pictures is most
			// likely a passer-by, and is not counted.
			j := personJSON(ps, lib, true)
			if j.Cover == nil || (j.Name == "" && j.Pictures < 5) {
				continue
			}
			out.PeopleCount++
			if len(out.People) < 12 {
				out.People = append(out.People, j)
			}
		}
	}
	writeJSON(w, http.StatusOK, out)
}
