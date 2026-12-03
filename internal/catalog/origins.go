package catalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sort"
	"time"
)

// Origin is what the place a file came from knew about it besides its
// bytes: Google Photos keeps a description, the albums, and sometimes a
// place and a date that are not written in the file. It is kept by content
// hash, so it stays with the picture when the file is moved, and applies to
// every copy of it. Unlike the search index it cannot be made again from
// the files, which is why it lives in the catalog.
type Origin struct {
	SHA256 string
	// From names where the facts come from: "google-photos".
	From string
	// Taken is when the picture was taken, zero if not known.
	Taken time.Time
	// Lat and Lon are where, if HasGPS.
	HasGPS   bool
	Lat, Lon float64
	// Description is what the owner wrote about it.
	Description string
	// Albums it was in, and the people named in it, each in order of name.
	Albums, People []string
	Favorite       bool
	// UpdatedAt is when these facts last changed.
	UpdatedAt time.Time
}

// Empty reports whether there is nothing worth keeping.
func (o Origin) Empty() bool {
	return o.Taken.IsZero() && !o.HasGPS && o.Description == "" && len(o.Albums) == 0 && len(o.People) == 0 && !o.Favorite
}

func union(a, b []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, list := range [][]string{a, b} {
		for _, s := range list {
			if s != "" && !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		}
	}
	sort.Strings(out)
	return out
}

func same(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// PutOrigin adds facts about the content o.SHA256 to those already known:
// albums and people are added, the rest is replaced by what o gives and
// kept where o gives nothing. Telling the same facts again changes nothing.
func (c *Catalog) PutOrigin(ctx context.Context, o Origin, now time.Time) error {
	if o.SHA256 == "" || o.Empty() {
		return nil
	}
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	old, found, err := origin(ctx, tx, o.SHA256)
	if err != nil {
		return err
	}
	merged := old
	merged.SHA256 = o.SHA256
	if o.From != "" {
		merged.From = o.From
	}
	if !o.Taken.IsZero() {
		merged.Taken = o.Taken
	}
	if o.HasGPS {
		merged.HasGPS, merged.Lat, merged.Lon = true, o.Lat, o.Lon
	}
	if o.Description != "" {
		merged.Description = o.Description
	}
	merged.Albums, merged.People = union(old.Albums, o.Albums), union(old.People, o.People)
	merged.Favorite = old.Favorite || o.Favorite
	if found && merged.From == old.From && merged.Taken.Equal(old.Taken) && merged.HasGPS == old.HasGPS && merged.Lat == old.Lat && merged.Lon == old.Lon &&
		merged.Description == old.Description && same(merged.Albums, old.Albums) && same(merged.People, old.People) && merged.Favorite == old.Favorite {
		return nil
	}
	albums, _ := json.Marshal(merged.Albums)
	people, _ := json.Marshal(merged.People)
	var taken, lat, lon any
	if !merged.Taken.IsZero() {
		taken = merged.Taken.Unix()
	}
	if merged.HasGPS {
		lat, lon = merged.Lat, merged.Lon
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO origins (sha256, origin, taken, lat, lon, description, albums, people, favorite, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (sha256) DO UPDATE SET origin = excluded.origin, taken = excluded.taken, lat = excluded.lat, lon = excluded.lon,
			description = excluded.description, albums = excluded.albums, people = excluded.people, favorite = excluded.favorite, updated_at = excluded.updated_at`,
		merged.SHA256, merged.From, taken, lat, lon, merged.Description, string(albums), string(people), merged.Favorite, now.UnixNano()); err != nil {
		return err
	}
	return tx.Commit()
}

const originCols = `sha256, origin, taken, lat, lon, description, albums, people, favorite, updated_at`

func scanOrigin(row scanner) (Origin, error) {
	var o Origin
	var taken sql.NullInt64
	var lat, lon sql.NullFloat64
	var albums, people string
	var updated int64
	if err := row.Scan(&o.SHA256, &o.From, &taken, &lat, &lon, &o.Description, &albums, &people, &o.Favorite, &updated); err != nil {
		return Origin{}, err
	}
	if taken.Valid {
		o.Taken = time.Unix(taken.Int64, 0).UTC()
	}
	if lat.Valid && lon.Valid {
		o.HasGPS, o.Lat, o.Lon = true, lat.Float64, lon.Float64
	}
	_ = json.Unmarshal([]byte(albums), &o.Albums)
	_ = json.Unmarshal([]byte(people), &o.People)
	o.UpdatedAt = time.Unix(0, updated)
	return o, nil
}

func origin(ctx context.Context, q interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}, sha string) (Origin, bool, error) {
	o, err := scanOrigin(q.QueryRowContext(ctx, `SELECT `+originCols+` FROM origins WHERE sha256 = ?`, sha))
	if errors.Is(err, sql.ErrNoRows) {
		return Origin{}, false, nil
	}
	return o, err == nil, err
}

// OriginOf returns what is known about the origin of some content.
func (c *Catalog) OriginOf(ctx context.Context, sha string) (Origin, bool, error) {
	return origin(ctx, c.rd, sha)
}

// Origins returns every Origin by content hash.
func (c *Catalog) Origins(ctx context.Context) (map[string]*Origin, error) {
	rows, err := c.rd.QueryContext(ctx, `SELECT `+originCols+` FROM origins`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]*Origin{}
	for rows.Next() {
		o, err := scanOrigin(rows)
		if err != nil {
			return nil, err
		}
		out[o.SHA256] = &o
	}
	return out, rows.Err()
}

// OriginsStamp changes whenever an Origin is added or changed.
func (c *Catalog) OriginsStamp(ctx context.Context) (int64, error) {
	var n, last sql.NullInt64
	err := c.rd.QueryRowContext(ctx, `SELECT COUNT(*), MAX(updated_at) FROM origins`).Scan(&n, &last)
	return n.Int64 ^ last.Int64, err
}
