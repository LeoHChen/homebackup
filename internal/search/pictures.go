package search

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/LeoHChen/homebackup/internal/thumbs"
)

// Searching by how pictures look. A caption says what the vision model
// thought worth saying; what it left out cannot be found by the caption. A
// picture model (tools/pictures) turns each picture's preview into numbers,
// and the words of a request into numbers of the same kind, close together
// when the words describe the picture. How close they are is added to the
// caption's score, so a picture is found by what it shows as well as by what
// was written about it.
//
// Like the descriptions, the numbers are kept in the index, keyed by content
// hash. The picture model runs on a computer at home: no picture leaves it.

// pictureVersion is stored with each picture's numbers. Raising it makes
// every picture be sent again.
const pictureVersion = 1

// pictureBatch is how many pictures one round sends; pictureCommit how many
// are stored together. Each store makes the next search reload the index, so
// they are stored in groups rather than one at a time.
const (
	pictureBatch  = 1000
	pictureCommit = 100
)

// pictureWeight is how much the picture's closeness to the request adds to
// the caption's score. Both are centered (see Index.snapshot), so an
// unrelated picture adds about nothing. Tried on 3,000 pictures of a real
// library with 30 requests, the top results judged by a vision model: 0 is
// the caption alone; 1.35 gave the most right pictures among the first five
// and ten (91% and 82%, from 88% and 80%) and about a tenth more right
// pictures above the cut; more than that did worse.
const pictureWeight = 1.35

const pictureSchema = `
-- The pictures the picture model has looked at.
CREATE TABLE IF NOT EXISTS picture_vectors (
	sha256  TEXT PRIMARY KEY,
	ver     INTEGER NOT NULL,
	model   TEXT NOT NULL DEFAULT '',
	vec     BLOB,             -- NULL when no picture could be made of the file
	made_at INTEGER NOT NULL
);
`

// PictureClient talks to the picture model service.
type PictureClient struct {
	// Endpoint is its address, such as "http://127.0.0.1:8423".
	Endpoint string
	HTTP     *http.Client
}

// NewPictureClient returns a client for the picture service at endpoint.
func NewPictureClient(endpoint string) *PictureClient {
	return &PictureClient{Endpoint: strings.TrimRight(endpoint, "/"), HTTP: &http.Client{Timeout: 2 * time.Minute}}
}

// call posts body to path and decodes the answer into out. The error wraps
// ErrUnavailable when the service cannot be reached or is not ready.
func (c *PictureClient) call(ctx context.Context, path, ctype string, body []byte, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Endpoint+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", ctype)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%w: picture service: %v", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return fmt.Errorf("%w: picture service: %v", ErrUnavailable, err)
	}
	if resp.StatusCode >= 500 && resp.StatusCode != http.StatusInternalServerError {
		return fmt.Errorf("%w: picture service: HTTP %d", ErrUnavailable, resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("picture service: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b[:min(len(b), 200)])))
	}
	if err := json.Unmarshal(b, out); err != nil {
		return fmt.Errorf("picture service: %w", err)
	}
	return nil
}

func pictureVec(s string) ([]float32, error) {
	raw, err := base64.StdEncoding.DecodeString(s)
	if err != nil || len(raw) == 0 || len(raw)%4 != 0 {
		return nil, errors.New("picture service: an answer without its numbers")
	}
	return normalize(decodeVec(raw)), nil
}

// Embed returns the numbers for a picture and the name of the model.
func (c *PictureClient) Embed(ctx context.Context, picture []byte) ([]float32, string, error) {
	var out struct {
		Model string `json:"model"`
		Emb   string `json:"emb"`
	}
	if err := c.call(ctx, "/embed", "application/octet-stream", picture, &out); err != nil {
		return nil, "", err
	}
	v, err := pictureVec(out.Emb)
	return v, out.Model, err
}

// EmbedTexts returns the numbers for the words of requests, one per text,
// and the name of the model.
func (c *PictureClient) EmbedTexts(ctx context.Context, texts []string) ([][]float32, string, error) {
	body, _ := json.Marshal(map[string]any{"texts": texts})
	var out struct {
		Model string   `json:"model"`
		Embs  []string `json:"embs"`
	}
	if err := c.call(ctx, "/text", "application/json", body, &out); err != nil {
		return nil, "", err
	}
	if len(out.Embs) != len(texts) {
		return nil, "", fmt.Errorf("picture service: %d answers for %d texts", len(out.Embs), len(texts))
	}
	vecs := make([][]float32, len(texts))
	for i, s := range out.Embs {
		v, err := pictureVec(s)
		if err != nil {
			return nil, "", err
		}
		vecs[i] = v
	}
	return vecs, out.Model, nil
}

// Health asks the picture service whether it is there and returns its model.
func (c *PictureClient) Health(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.Endpoint+"/health", nil)
	if err != nil {
		return "", err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return "", fmt.Errorf("%w: picture service: %v", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	var out struct {
		Model string `json:"model"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&out) != nil {
		return "", fmt.Errorf("%w: picture service: HTTP %d", ErrUnavailable, resp.StatusCode)
	}
	return out.Model, nil
}

// pictureRow is one picture's numbers, to be stored.
type pictureRow struct {
	sha   string
	model string
	vec   []float32 // nil: no picture could be made of the file
}

// setPictures stores the numbers of several pictures at once.
func (ix *Index) setPictures(ctx context.Context, rows []pictureRow, now time.Time) error {
	if len(rows) == 0 {
		return nil
	}
	tx, err := ix.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, r := range rows {
		if _, err := tx.ExecContext(ctx, `INSERT INTO picture_vectors (sha256, ver, model, vec, made_at) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (sha256) DO UPDATE SET ver = excluded.ver, model = excluded.model, vec = excluded.vec, made_at = excluded.made_at`,
			r.sha, pictureVersion, r.model, encodeVec(r.vec), now.Unix()); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// picturesDone returns the pictures a picture model has looked at, with
// the name of that model.
func (ix *Index) picturesDone(ctx context.Context) (map[string]string, error) {
	rows, err := ix.rd.QueryContext(ctx, `SELECT sha256, model FROM picture_vectors WHERE ver = ?`, pictureVersion)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var sha, model string
		if err := rows.Scan(&sha, &model); err != nil {
			return nil, err
		}
		out[sha] = model
	}
	return out, rows.Err()
}

// pictureVecs reads the numbers of every picture, for the snapshot.
func pictureVecs(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}) (map[string]pictureRow, error) {
	rows, err := q.QueryContext(ctx, `SELECT sha256, model, vec FROM picture_vectors WHERE ver = ? AND vec IS NOT NULL`, pictureVersion)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]pictureRow{}
	for rows.Next() {
		var r pictureRow
		var blob []byte
		if err := rows.Scan(&r.sha, &r.model, &blob); err != nil {
			return nil, err
		}
		if r.vec = decodeVec(blob); r.vec != nil {
			out[r.sha] = r
		}
	}
	return out, rows.Err()
}

// EmbedPictures sends the described pictures the picture model has not seen
// to the picture service, newest first, and stores their numbers. Pictures
// another model looked at are sent again: numbers of different models do not
// compare. It returns how many it sent and how many are left.
func (ix *Indexer) EmbedPictures(ctx context.Context) (sent, left int, err error) {
	if ix.Pictures == nil || ix.Service == nil {
		return 0, 0, nil
	}
	snap, err := ix.Index.snapshot(ctx)
	if err != nil {
		return 0, 0, err
	}
	lib, err := ix.Service.libraryFor(ctx, snap)
	if err != nil || lib == nil {
		return 0, 0, err
	}
	done, err := ix.Index.picturesDone(ctx)
	if err != nil {
		return 0, 0, err
	}
	// Which model the service runs; "" when it is away.
	model, herr := ix.Pictures.Health(ctx)
	// Only described pictures take part in search; one file of each content.
	var todo []*Item
	queued := map[string]bool{}
	for _, it := range lib.Items {
		sha := it.File.SHA256
		by, seen := done[sha]
		if (seen && (model == "" || by == model)) || queued[sha] || snap.bySHA[sha] == nil {
			continue
		}
		queued[sha] = true
		todo = append(todo, it)
	}
	ix.setPictureProgress(len(todo))
	if len(todo) == 0 {
		return 0, 0, nil
	}
	if herr != nil {
		return 0, len(todo), herr
	}
	if len(todo) > 50 {
		ix.Log.Info("picture search: looking at pictures", "pictures", len(todo))
	}
	var batch []pictureRow
	flush := func() error {
		err := ix.Index.setPictures(context.WithoutCancel(ctx), batch, time.Now())
		batch = batch[:0]
		return err
	}
	for _, it := range todo {
		if sent >= pictureBatch {
			break
		}
		if err = ctx.Err(); err != nil {
			break
		}
		f := it.File
		src, perr := ix.Engine.Store.DataPath(f.Source, f.Path)
		if perr != nil {
			continue
		}
		row := pictureRow{sha: f.SHA256, model: model}
		tp, terr := ix.Thumbs.Get(ctx, src, f.Name(), f.SHA256, thumbs.Large)
		switch {
		case terr == nil:
			jpeg, rerr := os.ReadFile(tp)
			if rerr != nil {
				continue
			}
			var by string
			row.vec, by, err = ix.Pictures.Embed(ctx, jpeg)
			if by != "" {
				row.model = by
			}
			if err != nil {
				if errors.Is(err, ErrUnavailable) || ctx.Err() != nil {
					break
				}
				// A picture the service cannot read is found by its caption alone.
				ix.Log.Warn("picture search: cannot look at a picture", "file", f.Path, "err", err)
				row.vec, err = nil, nil
			}
		case errors.Is(terr, thumbs.ErrUnsupported):
			// No picture can be made of it: nothing to look at.
		case ctx.Err() != nil:
			err = ctx.Err()
		default:
			continue // moved, deleted, or unreadable for now
		}
		if err != nil {
			break
		}
		batch = append(batch, row)
		sent++
		if len(batch) >= pictureCommit {
			if err = flush(); err != nil {
				break
			}
			ix.setPictureProgress(len(todo) - sent)
		}
	}
	// What was looked at before a stop is kept.
	if ferr := flush(); err == nil {
		err = ferr
	}
	left = len(todo) - sent
	ix.setPictureProgress(left)
	if sent > 0 {
		ix.Log.Info("picture search: looked at pictures", "pictures", sent, "left", left)
	}
	return sent, left, err
}

func (ix *Indexer) setPictureProgress(left int) {
	ix.mu.Lock()
	ix.picturesLeft = left
	ix.mu.Unlock()
}

// PicturesLeft is how many pictures the picture model has still to look at.
func (ix *Indexer) PicturesLeft() int {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	return ix.picturesLeft
}
