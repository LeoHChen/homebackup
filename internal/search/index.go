package search

import (
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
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
`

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

// Index stores descriptions and embeddings.
type Index struct {
	db *sql.DB

	mu     sync.Mutex
	loaded snapshotKey
	snap   *snapshot
}

// snapshot is the in-memory form of the index used for ranking.
type snapshot struct {
	docs []doc
	// mean is the average embedding, which has been subtracted from every
	// doc.vec; nil when there are too few items for that to be meaningful.
	mean []float32
}

type snapshotKey struct {
	count int64
	last  int64
}

type doc struct {
	sha    string
	vec    []float32 // unit length; centered when the snapshot has a mean
	model  string
	lower  string // caption, tags, and text in lower case, for keyword matching
	labels Labels
}

// OpenIndex opens (or creates) the index database at path.
func OpenIndex(dbPath string) (*Index, error) {
	db, err := sql.Open("sqlite", "file:"+dbPath+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(10000)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(indexSchema); err != nil {
		db.Close()
		return nil, err
	}
	return &Index{db: db}, nil
}

// Close closes the database.
func (ix *Index) Close() error { return ix.db.Close() }

// Done reports whether sha needs no (more) work: it is described, or it
// failed too often to try again.
func (ix *Index) Done(ctx context.Context, sha string) (bool, error) {
	var failed string
	var attempts int
	err := ix.db.QueryRowContext(ctx, `SELECT error, attempts FROM media WHERE sha256 = ?`, sha).Scan(&failed, &attempts)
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
		(sha256, kind, caption, tags, text, vision_model, embed_model, embedding, indexed_at, error, attempts)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, '', 0)
		ON CONFLICT (sha256) DO UPDATE SET kind = excluded.kind, caption = excluded.caption, tags = excluded.tags,
			text = excluded.text, vision_model = excluded.vision_model, embed_model = excluded.embed_model,
			embedding = excluded.embedding, indexed_at = excluded.indexed_at, error = '', attempts = 0`,
		e.SHA256, e.Kind, e.Caption, string(tags), e.Text, e.VisionModel, e.EmbedModel, encodeVec(e.Embedding), e.IndexedAt.UnixNano())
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
	err := ix.db.QueryRowContext(ctx, `SELECT kind, caption, tags, text, vision_model, embed_model, indexed_at, error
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
	var s Stats
	err := ix.db.QueryRowContext(ctx, `SELECT COUNT(CASE WHEN error = '' THEN 1 END), COUNT(CASE WHEN error <> '' THEN 1 END) FROM media`).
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
	ix.mu.Lock()
	defer ix.mu.Unlock()
	var key snapshotKey
	if err := ix.db.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(MAX(indexed_at), 0) FROM media`).Scan(&key.count, &key.last); err != nil {
		return nil, err
	}
	if key == ix.loaded && ix.snap != nil {
		return ix.snap, nil
	}
	rows, err := ix.db.QueryContext(ctx, `SELECT sha256, kind, caption, tags, text, embed_model, embedding FROM media WHERE error = ''`)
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
		_ = json.Unmarshal([]byte(tags), &d.labels.Tags)
		d.vec = decodeVec(blob)
		d.lower = strings.ToLower(d.labels.Caption + "\n" + strings.Join(d.labels.Tags, "\n") + "\n" + d.labels.Text)
		docs = append(docs, d)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	snap := &snapshot{docs: docs}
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
