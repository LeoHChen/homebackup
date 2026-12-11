package search

import (
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite" // pure-Go SQLite driver
)

// The index is its own database next to the catalog: it is derived data
// that can be deleted and rebuilt, and writing it never blocks file sync.
// Rows are keyed by content hash, so a moved, renamed, or duplicated file
// keeps its description.
const indexSchema = `
CREATE TABLE IF NOT EXISTS media (
	sha256       TEXT PRIMARY KEY,
	kind         TEXT NOT NULL DEFAULT '',
	caption      TEXT NOT NULL DEFAULT '',
	tags         TEXT NOT NULL DEFAULT '[]',
	text         TEXT NOT NULL DEFAULT '',
	vision_model TEXT NOT NULL DEFAULT '',
	embed_model  TEXT NOT NULL DEFAULT '',
	embedding    BLOB,
	indexed_at   INTEGER NOT NULL,
	error        TEXT NOT NULL DEFAULT '',
	attempts     INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS media_indexed ON media (indexed_at);
CREATE TABLE IF NOT EXISTS tag_categories (
	tag      TEXT PRIMARY KEY,
	category TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS file_meta (
	sha256      TEXT PRIMARY KEY,
	ver         INTEGER NOT NULL,            -- the metaVersion this row was read with
	video       INTEGER NOT NULL DEFAULT 0,
	taken       INTEGER,                     -- Unix seconds of the wall clock where it was taken
	zone_min    INTEGER,                     -- offset of that clock from UTC, when known
	lat         REAL,
	lon         REAL,
	make        TEXT NOT NULL DEFAULT '',
	model       TEXT NOT NULL DEFAULT '',
	width       INTEGER NOT NULL DEFAULT 0,
	height      INTEGER NOT NULL DEFAULT 0,
	duration_ms INTEGER NOT NULL DEFAULT 0,
	bytes       INTEGER NOT NULL DEFAULT 0,
	look        BLOB
);
CREATE TABLE IF NOT EXISTS pair_verdicts (
	a     TEXT NOT NULL,
	b     TEXT NOT NULL,
	same  INTEGER NOT NULL,
	model TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (a, b)
);
` + guessSchema + peopleSchema + modelUsageSchema + pictureSchema

// maxAttempts is how often a file that the model cannot describe is retried.
const maxAttempts = 3

// Entry is the description of one photo or video.
type Entry struct {
	SHA256 string
	Labels
	VisionModel string
	EmbedModel  string
	// Embedding is L2-normalized.
	Embedding []float32
	IndexedAt time.Time
}

// Meta is what a photo or video file says about itself (see package meta),
// plus how it looks. It is kept for every picture, described or not: the
// timeline is made from it, and stacks of similar pictures.
type Meta struct {
	// Video is true for a video.
	Video bool
	// Taken is the capture time as the wall clock where it was taken; zero
	// when the file does not say.
	Taken time.Time
	// ZoneMin is the offset of Taken from UTC in minutes, if HasZone.
	HasZone bool
	ZoneMin int
	// Lat and Lon are where it was taken, if HasGPS.
	HasGPS   bool
	Lat, Lon float64
	// Make and Model name the camera.
	Make, Model string
	// Width and Height are the size in pixels as displayed.
	Width, Height int
	// Duration is the length of a video.
	Duration time.Duration
	// Look is a small description of how the picture looks (see Look), nil
	// when it could not be made.
	Look []byte
	// Bytes is the file size.
	Bytes int64
}

// metaVersion is stored with each item's Meta. Raising it makes the next
// pass read the Meta of older items again.
const metaVersion = 3

// Index stores descriptions and embeddings.
type Index struct {
	db *sql.DB
	rd *sql.DB

	mu     sync.Mutex
	loaded snapshotKey
	snap   *snapshot

	people peopleCache
}

// snapshot is the in-memory form of the index used for ranking.
type snapshot struct {
	stats Stats
	docs  []doc
	// mean is the average embedding, which has been subtracted from every
	// doc.vec; nil when there are too few items for that to be meaningful.
	mean []float32
	// bySHA finds a doc; stacks holds the groups of similar pictures by ID.
	bySHA  map[string]*doc
	stacks map[string][]*doc
	// metas holds the Meta of every file that has one, described or not.
	metas map[string]*Meta
	// cameras are the cameras the pictures were taken with, most used first.
	cameras []camera
	// facts is what the model is told about the library, made on first use.
	factsOnce sync.Once
	facts     LibraryFacts
	// guesses holds where the model thinks pictures were taken that do
	// not say so, and the pictures it could not place.
	guesses map[string]*PlaceGuess
	// tagCount says how many pictures have each tag (in lower case), made
	// on first use.
	tagsOnce sync.Once
	tagCount map[string]int
	// pmean is the average of the pictures' numbers from the picture model
	// (see pictures.go), subtracted from every doc.pvec; nil when there are
	// too few of them.
	pmean []float32
}

type snapshotKey struct {
	count int64
	last  int64
	meta  int64 // changes when Meta is read or an embedding is refreshed
	files int64 // changes when the Meta of a file is added
	guess int64 // changes with every round of answers of the model about places
	pairs int64 // changes with every verdict on a pair of pictures
	pics  int64 // changes when the picture model has looked at more pictures
}

type doc struct {
	sha   string
	vec   []float32 // unit length; centered when the snapshot has a mean
	model string
	lower string // caption and tags in lower case, for keyword matching
	// lowerText is the text read in the picture, in lower case. It is kept
	// apart: a word on a sign or a shirt says less than the description.
	lowerText string
	labels    Labels
	meta      Meta
	// stack is the group of similar pictures this one is in, if any.
	stack *StackRef
	// pvec is how the picture looks to the picture model (pictures.go), unit
	// length and centered like vec; nil when it has not looked yet. pmodel
	// names that model.
	pvec   []float32
	pmodel string
}

// OpenIndex opens (or creates) the index database at path.
func OpenIndex(dbPath string) (*Index, error) {
	return OpenIndexContext(context.Background(), dbPath)
}

// OpenIndexContext opens the database and applies any schema updates.
func OpenIndexContext(ctx context.Context, dbPath string) (*Index, error) {
	db, err := sql.Open("sqlite", "file:"+dbPath+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(10000)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, indexSchema); err != nil {
		db.Close()
		return nil, err
	}
	if err := migrateIndex(ctx, db); err != nil {
		db.Close()
		return nil, err
	}
	// In WAL mode these readers can use the last committed data while a
	// write transaction holds the single writer.
	rd, err := sql.Open("sqlite", "file:"+dbPath+"?_pragma=query_only(1)&_pragma=busy_timeout(5000)")
	if err != nil {
		db.Close()
		return nil, err
	}
	rd.SetMaxOpenConns(4)
	if err := rd.PingContext(ctx); err != nil {
		rd.Close()
		db.Close()
		return nil, fmt.Errorf("open for reading: %w", err)
	}
	return &Index{db: db, rd: rd}, nil
}

// migrateIndex adds the columns that later versions introduced.
func migrateIndex(ctx context.Context, db *sql.DB) error {
	have := map[string]bool{}
	rows, err := db.QueryContext(ctx, `SELECT name FROM pragma_table_info('media')`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return err
		}
		have[name] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, col := range []struct{ name, def string }{
		// taken, phash, bytes, meta_done, and look are no longer used: see file_meta.
		{"taken", "INTEGER"},
		{"phash", "INTEGER"},
		{"bytes", "INTEGER NOT NULL DEFAULT 0"},
		{"meta_done", "INTEGER NOT NULL DEFAULT 0"},
		{"look", "BLOB"},
		{"embed_ver", "INTEGER NOT NULL DEFAULT 0"}, // the embedVersion the embedding was made with
	} {
		if !have[col.name] {
			if _, err := db.ExecContext(ctx, `ALTER TABLE media ADD COLUMN `+col.name+` `+col.def); err != nil {
				return err
			}
		}
	}
	// Capture times used to be kept with the descriptions. Carry them over
	// (as an older version, so the files are read again for the rest) to keep
	// stacks in place meanwhile.
	if _, err := db.ExecContext(ctx, `INSERT OR IGNORE INTO file_meta (sha256, ver, taken, bytes, look)
		SELECT sha256, 2, taken, bytes, look FROM media WHERE meta_done > 0 AND NOT EXISTS (SELECT 1 FROM file_meta LIMIT 1)`); err != nil {
		return err
	}
	// Version 2 stopped embedding the text found in photos. Items without
	// such text have the embedding they would get now.
	_, err = db.ExecContext(ctx, `UPDATE media SET embed_ver = ? WHERE embed_ver < ? AND (text = '' OR kind IN ('document', 'screenshot') OR error <> '')`,
		embedVersion, embedVersion)
	return err
}

// embedVersion is stored with each embedding and raised when the text that
// is embedded for an item changes (see docText), so older embeddings are
// recomputed.
const embedVersion = 2

// StaleEmbeddings returns up to limit described items whose embedding was
// made by an older embedVersion.
func (ix *Index) StaleEmbeddings(ctx context.Context, limit int) ([]Entry, error) {
	rows, err := ix.rd.QueryContext(ctx, `SELECT sha256, kind, caption, tags, text FROM media
		WHERE error = '' AND embed_ver < ? LIMIT ?`, embedVersion, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Entry
	for rows.Next() {
		var e Entry
		var tags string
		if err := rows.Scan(&e.SHA256, &e.Kind, &e.Caption, &tags, &e.Text); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(tags), &e.Tags)
		out = append(out, e)
	}
	return out, rows.Err()
}

// SetEmbedding replaces the embedding of an item.
func (ix *Index) SetEmbedding(ctx context.Context, sha string, vec []float32, model string) error {
	_, err := ix.db.ExecContext(ctx, `UPDATE media SET embedding = ?, embed_model = ?, embed_ver = ? WHERE sha256 = ?`,
		encodeVec(vec), model, embedVersion, sha)
	return err
}

// MetaVersions returns the metaVersion each file's Meta was read with.
// Files that are missing, or below the current version, need reading.
func (ix *Index) MetaVersions(ctx context.Context) (map[string]int, error) {
	rows, err := ix.rd.QueryContext(ctx, `SELECT sha256, ver FROM file_meta`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var sha string
		var v int
		if err := rows.Scan(&sha, &v); err != nil {
			return nil, err
		}
		out[sha] = v
	}
	return out, rows.Err()
}

// MetaCurrent is the version MetaVersions reports for a file that needs no
// reading.
const MetaCurrent = metaVersion

// SetMeta stores the Meta of a file.
func (ix *Index) SetMeta(ctx context.Context, sha string, m Meta) error {
	var taken, zone, lat, lon any
	if !m.Taken.IsZero() {
		taken = m.Taken.Unix()
	}
	if m.HasZone {
		zone = m.ZoneMin
	}
	if m.HasGPS {
		lat, lon = m.Lat, m.Lon
	}
	_, err := ix.db.ExecContext(ctx, `INSERT INTO file_meta
		(sha256, ver, video, taken, zone_min, lat, lon, make, model, width, height, duration_ms, bytes, look)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (sha256) DO UPDATE SET ver = excluded.ver, video = excluded.video, taken = excluded.taken,
			zone_min = excluded.zone_min, lat = excluded.lat, lon = excluded.lon, make = excluded.make,
			model = excluded.model, width = excluded.width, height = excluded.height,
			duration_ms = excluded.duration_ms, bytes = excluded.bytes, look = excluded.look`,
		sha, metaVersion, m.Video, taken, zone, lat, lon, m.Make, m.Model, m.Width, m.Height, m.Duration.Milliseconds(), m.Bytes, m.Look)
	return err
}

// metaRow reads one file's Meta from the database (not the snapshot, which
// would be rebuilt after every write during a long pass).
func (ix *Index) metaRow(ctx context.Context, sha string) (Meta, bool, error) {
	var m Meta
	err := ix.rd.QueryRowContext(ctx, `SELECT look FROM file_meta WHERE sha256 = ?`, sha).Scan(&m.Look)
	if errors.Is(err, sql.ErrNoRows) {
		return m, false, nil
	}
	return m, err == nil, err
}

// MetaOf returns the Meta of a file, if it has been read.
func (ix *Index) MetaOf(ctx context.Context, sha string) (Meta, bool, error) {
	snap, err := ix.snapshot(ctx)
	if err != nil {
		return Meta{}, false, err
	}
	if m := snap.metas[sha]; m != nil {
		return *m, true, nil
	}
	return Meta{}, false, nil
}

// loadMetas reads every file's Meta.
func loadMetas(ctx context.Context, tx *sql.Tx) (map[string]*Meta, error) {
	rows, err := tx.QueryContext(ctx, `SELECT sha256, video, taken, zone_min, lat, lon, make, model, width, height, duration_ms, bytes, look FROM file_meta`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]*Meta{}
	for rows.Next() {
		var sha string
		var m Meta
		var taken, zone sql.NullInt64
		var lat, lon sql.NullFloat64
		var ms int64
		if err := rows.Scan(&sha, &m.Video, &taken, &zone, &lat, &lon, &m.Make, &m.Model, &m.Width, &m.Height, &ms, &m.Bytes, &m.Look); err != nil {
			return nil, err
		}
		if taken.Valid {
			m.Taken = time.Unix(taken.Int64, 0).UTC()
		}
		if zone.Valid {
			m.HasZone, m.ZoneMin = true, int(zone.Int64)
		}
		if lat.Valid && lon.Valid {
			m.HasGPS, m.Lat, m.Lon = true, lat.Float64, lon.Float64
		}
		m.Duration = time.Duration(ms) * time.Millisecond
		out[sha] = &m
	}
	return out, rows.Err()
}

// Close closes the database.
func (ix *Index) Close() error {
	return errors.Join(ix.rd.Close(), ix.db.Close())
}

// Done reports whether sha needs no (more) work: it is described, or it
// failed too often to try again.
func (ix *Index) Done(ctx context.Context, sha string) (bool, error) {
	var failed string
	var attempts int
	err := ix.rd.QueryRowContext(ctx, `SELECT error, attempts FROM media WHERE sha256 = ?`, sha).Scan(&failed, &attempts)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return failed == "" || attempts >= maxAttempts, nil
}

// Put stores a description, replacing an earlier one or a failure.
func (ix *Index) Put(ctx context.Context, e Entry) error {
	tags, _ := json.Marshal(e.Tags)
	if e.Tags == nil {
		tags = []byte("[]")
	}
	_, err := ix.db.ExecContext(ctx, `INSERT INTO media
		(sha256, kind, caption, tags, text, vision_model, embed_model, embedding, indexed_at, error, attempts, embed_ver)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, '', 0, ?)
		ON CONFLICT (sha256) DO UPDATE SET kind = excluded.kind, caption = excluded.caption, tags = excluded.tags,
			text = excluded.text, vision_model = excluded.vision_model, embed_model = excluded.embed_model,
			embedding = excluded.embedding, indexed_at = excluded.indexed_at, error = '', attempts = 0,
			embed_ver = excluded.embed_ver`,
		e.SHA256, e.Kind, e.Caption, string(tags), e.Text, e.VisionModel, e.EmbedModel, encodeVec(e.Embedding), e.IndexedAt.UnixNano(),
		embedVersion)
	return err
}

// Fail records that sha could not be described. permanent stops retries.
func (ix *Index) Fail(ctx context.Context, sha string, cause error, permanent bool, now time.Time) error {
	n := 1
	if permanent {
		n = maxAttempts
	}
	_, err := ix.db.ExecContext(ctx, `INSERT INTO media (sha256, indexed_at, error, attempts) VALUES (?, ?, ?, ?)
		ON CONFLICT (sha256) DO UPDATE SET error = excluded.error, indexed_at = excluded.indexed_at,
			attempts = media.attempts + excluded.attempts`,
		sha, now.UnixNano(), cause.Error(), n)
	return err
}

// Get returns the description of sha.
func (ix *Index) Get(ctx context.Context, sha string) (Entry, bool, error) {
	e := Entry{SHA256: sha}
	var tags string
	var at int64
	var failed string
	err := ix.rd.QueryRowContext(ctx, `SELECT kind, caption, tags, text, vision_model, embed_model, indexed_at, error
		FROM media WHERE sha256 = ?`, sha).Scan(&e.Kind, &e.Caption, &tags, &e.Text, &e.VisionModel, &e.EmbedModel, &at, &failed)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && failed != "") {
		return Entry{}, false, nil
	}
	if err != nil {
		return Entry{}, false, err
	}
	_ = json.Unmarshal([]byte(tags), &e.Tags)
	e.IndexedAt = time.Unix(0, at).UTC()
	return e, true, nil
}

// Stats counts described and failed items.
type Stats struct {
	Indexed int64
	Failed  int64
}

// Stats returns how much is in the index.
func (ix *Index) Stats(ctx context.Context) (Stats, error) {
	if v := ix.browsing(ctx); v != nil {
		return v.snap.stats, nil
	}
	var s Stats
	err := ix.rd.QueryRowContext(ctx, `SELECT COUNT(CASE WHEN error = '' THEN 1 END), COUNT(CASE WHEN error <> '' THEN 1 END) FROM media`).
		Scan(&s.Indexed, &s.Failed)
	return s, err
}

// centerMin is how many items it takes before embeddings are centered.
const centerMin = 50

// snapshot returns the described items, reloading them when another
// goroutine or process (homebackupd index) has added to the database.
//
// Descriptions of photos all read alike ("A person stands in..."), so
// their embeddings share one large common component and every query is
// about equally close to every photo. Subtracting the collection's average
// embedding removes that component: unrelated items then score around 0
// and real matches stand out.
func (ix *Index) snapshot(ctx context.Context) (*snapshot, error) {
	if v := ix.browsing(ctx); v != nil {
		return v.snap, nil
	}
	ix.mu.Lock()
	defer ix.mu.Unlock()
	// Read the cache key and its data from the same committed snapshot.
	tx, err := ix.rd.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var key snapshotKey
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(MAX(indexed_at), 0), COALESCE(SUM(embed_ver), 0),
		(SELECT COUNT(*) + 1000000 * COALESCE(SUM(same), 0) FROM pair_verdicts),
		(SELECT COUNT(*) + 1000000 * COALESCE(SUM(ver), 0) FROM file_meta),
		(SELECT COALESCE(MAX(n), 0) FROM place_guess_rounds),
		(SELECT COUNT(*) + 1000000 * COALESCE(MAX(made_at), 0) FROM picture_vectors) FROM media`).Scan(&key.count, &key.last, &key.meta, &key.pairs, &key.files, &key.guess, &key.pics); err != nil {
		return nil, err
	}
	if key == ix.loaded && ix.snap != nil {
		return ix.snap, nil
	}
	metas, err := loadMetas(ctx, tx)
	if err != nil {
		return nil, err
	}
	pics, err := pictureVecs(ctx, tx)
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT sha256, kind, caption, tags, text, embed_model, embedding
		FROM media WHERE error = ''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	docs := make([]doc, 0, key.count)
	for rows.Next() {
		var d doc
		var tags string
		var blob []byte
		if err := rows.Scan(&d.sha, &d.labels.Kind, &d.labels.Caption, &tags, &d.labels.Text, &d.model, &blob); err != nil {
			return nil, err
		}
		if m := metas[d.sha]; m != nil {
			d.meta = *m
		}
		_ = json.Unmarshal([]byte(tags), &d.labels.Tags)
		d.vec = decodeVec(blob)
		if p, ok := pics[d.sha]; ok {
			d.pvec, d.pmodel = p.vec, p.model
		}
		d.lower = strings.ToLower(d.labels.Caption + "\n" + strings.Join(d.labels.Tags, "\n"))
		d.lowerText = strings.ToLower(d.labels.Text)
		docs = append(docs, d)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	verdicts, err := pairVerdicts(ctx, tx)
	if err != nil {
		return nil, err
	}
	guesses, err := placeGuesses(ctx, tx)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	snap := &snapshot{docs: docs, metas: metas, guesses: guesses, stats: Stats{Indexed: int64(len(docs)), Failed: key.count - int64(len(docs))}}
	if dim, n := commonDim(docs); n >= centerMin {
		mean := make([]float32, dim)
		for _, d := range docs {
			if len(d.vec) == dim {
				for i, f := range d.vec {
					mean[i] += f
				}
			}
		}
		for i := range mean {
			mean[i] /= float32(n)
		}
		snap.mean = mean
		for i := range docs {
			if len(docs[i].vec) == dim {
				docs[i].vec = center(docs[i].vec, mean)
			}
		}
	}
	snap.pmean = centerPictures(docs)
	snap.bySHA = make(map[string]*doc, len(docs))
	for i := range docs {
		snap.bySHA[docs[i].sha] = &docs[i]
	}
	snap.buildStacks(verdicts)
	snap.cameras = camerasOf(metas)
	ix.snap, ix.loaded = snap, key
	return snap, nil
}

// commonDim returns the most common embedding size and how many docs have it.
func commonDim(docs []doc) (dim, n int) {
	counts := map[int]int{}
	for _, d := range docs {
		if len(d.vec) > 0 {
			counts[len(d.vec)]++
		}
	}
	for d, c := range counts {
		if c > n {
			dim, n = d, c
		}
	}
	return dim, n
}

// centerPictures subtracts the average of the pictures' numbers from each,
// as for the captions: pictures share a large common part too. It returns
// the average, or nil when there are too few pictures for it to mean much;
// the pictures then take no part in ranking.
func centerPictures(docs []doc) []float32 {
	counts := map[int]int{}
	for i := range docs {
		if n := len(docs[i].pvec); n > 0 {
			counts[n]++
		}
	}
	dim, n := 0, 0
	for d, c := range counts {
		if c > n {
			dim, n = d, c
		}
	}
	if n < centerMin {
		return nil
	}
	mean := make([]float32, dim)
	for i := range docs {
		if len(docs[i].pvec) == dim {
			for j, f := range docs[i].pvec {
				mean[j] += f
			}
		}
	}
	for j := range mean {
		mean[j] /= float32(n)
	}
	for i := range docs {
		if len(docs[i].pvec) == dim {
			docs[i].pvec = center(docs[i].pvec, mean)
		} else {
			docs[i].pvec = nil // another model's: not comparable
		}
	}
	return mean
}

// center subtracts mean from v and scales the result to unit length.
func center(v, mean []float32) []float32 {
	out := make([]float32, len(v))
	for i := range v {
		out[i] = v[i] - mean[i]
	}
	return normalize(out)
}

// TagCount is how many items carry a tag.
type TagCount struct {
	Tag   string `json:"tag"`
	Count int    `json:"count"`
}

// TopTags returns the n most common tags.
func (ix *Index) TopTags(ctx context.Context, n int) ([]TagCount, error) {
	snap, err := ix.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	counts := map[string]int{}
	for _, d := range snap.docs {
		for _, t := range d.labels.Tags {
			counts[t]++
		}
	}
	out := make([]TagCount, 0, len(counts))
	for t, c := range counts {
		out = append(out, TagCount{t, c})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Tag < out[j].Tag
	})
	if len(out) > n {
		out = out[:n]
	}
	return out, nil
}

func encodeVec(v []float32) []byte {
	if len(v) == 0 {
		return nil
	}
	b := make([]byte, 4*len(v))
	for i, f := range v {
		binary.LittleEndian.PutUint32(b[4*i:], math.Float32bits(f))
	}
	return b
}

func decodeVec(b []byte) []float32 {
	if len(b) == 0 || len(b)%4 != 0 {
		return nil
	}
	v := make([]float32, len(b)/4)
	for i := range v {
		v[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:]))
	}
	return v
}

// normalize scales v to unit length, so a dot product is the cosine.
func normalize(v []float32) []float32 {
	var sum float64
	for _, f := range v {
		sum += float64(f) * float64(f)
	}
	if sum == 0 {
		return v
	}
	inv := float32(1 / math.Sqrt(sum))
	out := make([]float32, len(v))
	for i, f := range v {
		out[i] = f * inv
	}
	return out
}
