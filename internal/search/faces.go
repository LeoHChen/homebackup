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

// People. A face service (tools/faces) finds the faces in each picture and
// gives for each a list of numbers that is alike for pictures of the same
// person. The faces are kept in the index and grouped into people here
// (people.go); the owner gives the groups names.
//
// Like the descriptions, all of this is in the index beside the files and
// is keyed by content hash. The face service runs on a computer at home,
// so no face leaves it.

// faceVersion is stored with each scan. Raising it scans every picture
// again; the people made so far are then put together anew.
const faceVersion = 1

// faceBatch is how many pictures are scanned before the faces found are
// grouped and shown.
const faceBatch = 400

// faceMinScore is how sure the detector must be for a face to be kept.
const faceMinScore = 0.5

const peopleSchema = `
-- The pictures the face service has looked at, with or without faces.
CREATE TABLE IF NOT EXISTS face_scans (
	sha256     TEXT PRIMARY KEY,
	ver        INTEGER NOT NULL,
	model      TEXT NOT NULL DEFAULT '',
	faces      INTEGER NOT NULL,
	scanned_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS faces (
	id     INTEGER PRIMARY KEY AUTOINCREMENT,
	sha256 TEXT NOT NULL,
	x REAL NOT NULL, y REAL NOT NULL, w REAL NOT NULL, h REAL NOT NULL, -- parts of the picture
	score  REAL NOT NULL,
	px     INTEGER NOT NULL,           -- its size in the picture that was scanned
	eyes   REAL NOT NULL,              -- eye distance over face width: small for a face from the side
	emb    BLOB NOT NULL,
	person INTEGER NOT NULL DEFAULT 0, -- persons.id, 0 for none
	fixed  INTEGER NOT NULL DEFAULT 0, -- the owner decided whose it is (or that it is nobody's)
	seen   INTEGER NOT NULL DEFAULT 0  -- grouping has considered it
);
CREATE INDEX IF NOT EXISTS faces_sha ON faces (sha256);
CREATE INDEX IF NOT EXISTS faces_person ON faces (person);
CREATE TABLE IF NOT EXISTS persons (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	name       TEXT NOT NULL DEFAULT '',
	hidden     INTEGER NOT NULL DEFAULT 0,
	cover      INTEGER NOT NULL DEFAULT 0, -- faces.id chosen by the owner, 0 for the best one
	mean       BLOB,                       -- the average of its faces' numbers
	created_at INTEGER NOT NULL
);
-- "This face is not that person", and "these two are different people".
CREATE TABLE IF NOT EXISTS face_denials (face INTEGER NOT NULL, person INTEGER NOT NULL, PRIMARY KEY (face, person));
CREATE TABLE IF NOT EXISTS person_denials (a INTEGER NOT NULL, b INTEGER NOT NULL, PRIMARY KEY (a, b));
-- Counts the changes to faces and people that are complete.
CREATE TABLE IF NOT EXISTS people_rounds (
	id INTEGER PRIMARY KEY CHECK (id = 1),
	n  INTEGER NOT NULL
);
`

// FoundFace is one face as the face service reports it.
type FoundFace struct {
	// X, Y, W, and H are the box around the face, as parts of the
	// picture's width and height.
	X, Y, W, H float64
	Score      float64
	// Px is the face's size in the picture that was sent, and Eyes the
	// distance between the eyes over the width of the face.
	Px        int
	Eyes      float64
	Embedding []float32
}

// FaceClient talks to the face service.
type FaceClient struct {
	// Endpoint is its address, such as "http://127.0.0.1:8421".
	Endpoint string
	HTTP     *http.Client
}

// NewFaceClient returns a client for the face service at endpoint.
func NewFaceClient(endpoint string) *FaceClient {
	return &FaceClient{Endpoint: strings.TrimRight(endpoint, "/"), HTTP: &http.Client{Timeout: 2 * time.Minute}}
}

// Detect returns the faces in a picture and the name of the model that
// found them. The error wraps ErrUnavailable when the service cannot be
// reached.
func (c *FaceClient) Detect(ctx context.Context, picture []byte) ([]FoundFace, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Endpoint+"/detect", bytes.NewReader(picture))
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
		return nil, "", fmt.Errorf("%w: face service: %v", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return nil, "", fmt.Errorf("%w: face service: %v", ErrUnavailable, err)
	}
	if resp.StatusCode >= 500 && resp.StatusCode != http.StatusInternalServerError {
		return nil, "", fmt.Errorf("%w: face service: HTTP %d", ErrUnavailable, resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("face service: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body[:min(len(body), 200)])))
	}
	var out struct {
		Model string `json:"model"`
		Faces []struct {
			X, Y, W, H float64
			Score      float64 `json:"score"`
			Px         int     `json:"px"`
			Eyes       float64 `json:"eyes"`
			Emb        string  `json:"emb"`
		} `json:"faces"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, "", fmt.Errorf("face service: %w", err)
	}
	faces := make([]FoundFace, 0, len(out.Faces))
	for _, f := range out.Faces {
		raw, err := base64.StdEncoding.DecodeString(f.Emb)
		if err != nil || len(raw) == 0 || len(raw)%4 != 0 {
			return nil, "", errors.New("face service: a face without its numbers")
		}
		faces = append(faces, FoundFace{X: f.X, Y: f.Y, W: f.W, H: f.H, Score: f.Score, Px: f.Px, Eyes: f.Eyes, Embedding: normalize(decodeVec(raw))})
	}
	return faces, out.Model, nil
}

// Health asks the face service whether it is there and returns its model.
func (c *FaceClient) Health(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.Endpoint+"/health", nil)
	if err != nil {
		return "", err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return "", fmt.Errorf("%w: face service: %v", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	var out struct {
		Model string `json:"model"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&out) != nil {
		return "", fmt.Errorf("%w: face service: HTTP %d", ErrUnavailable, resp.StatusCode)
	}
	return out.Model, nil
}

// SetFaces stores the faces found in a picture, in place of any stored
// for it before.
func (ix *Index) SetFaces(ctx context.Context, sha, model string, faces []FoundFace, now time.Time) error {
	tx, err := ix.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM faces WHERE sha256 = ?`, sha); err != nil {
		return err
	}
	kept := 0
	for _, f := range faces {
		if f.Score < faceMinScore || len(f.Embedding) == 0 {
			continue
		}
		kept++
		if _, err := tx.ExecContext(ctx, `INSERT INTO faces (sha256, x, y, w, h, score, px, eyes, emb) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			sha, f.X, f.Y, f.W, f.H, f.Score, f.Px, f.Eyes, encodeVec(f.Embedding)); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO face_scans (sha256, ver, model, faces, scanned_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (sha256) DO UPDATE SET ver = excluded.ver, model = excluded.model, faces = excluded.faces, scanned_at = excluded.scanned_at`,
		sha, faceVersion, model, kept, now.Unix()); err != nil {
		return err
	}
	return tx.Commit()
}

// faceScans returns the pictures that have been scanned for faces.
func (ix *Index) faceScans(ctx context.Context) (map[string]bool, error) {
	rows, err := ix.rd.QueryContext(ctx, `SELECT sha256 FROM face_scans WHERE ver = ?`, faceVersion)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var sha string
		if err := rows.Scan(&sha); err != nil {
			return nil, err
		}
		out[sha] = true
	}
	return out, rows.Err()
}

// publishPeople makes the changes to faces and people since the last call
// count for what the pages show.
func publishPeople(ctx context.Context, db interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}) error {
	_, err := db.ExecContext(ctx, `INSERT INTO people_rounds (id, n) VALUES (1, 1) ON CONFLICT (id) DO UPDATE SET n = n + 1`)
	return err
}

// Unscanned lists the pictures the face service has not looked at: photos
// and videos, the newest first, without the screenshots and documents the
// descriptions know of.
func (l *Library) Unscanned(snap *snapshot, scanned map[string]bool) []*Item {
	var out []*Item
	for _, it := range l.Items {
		sha := it.File.SHA256
		if scanned[sha] {
			continue
		}
		if d := snap.bySHA[sha]; d != nil && textIsContent(d.labels.Kind) {
			continue
		}
		out = append(out, it)
	}
	return out
}

// ScanFaces sends pictures that have not been looked at to the face
// service, stores the faces found, and groups them into people. It returns
// how many pictures it sent and how many are left.
func (ix *Indexer) ScanFaces(ctx context.Context) (scanned, left int, err error) {
	if ix.Faces == nil || ix.Service == nil {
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
	done, err := ix.Index.faceScans(ctx)
	if err != nil {
		return 0, 0, err
	}
	todo := lib.Unscanned(snap, done)
	ix.setFaceProgress(len(todo))
	if len(todo) > 0 {
		if _, err := ix.Faces.Health(ctx); err != nil {
			return 0, len(todo), err
		}
		ix.Log.Info("people: looking for faces", "pictures", len(todo))
	}
	found := 0
	for _, it := range todo {
		if scanned >= faceBatch {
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
		var faces []FoundFace
		model := ""
		tp, terr := ix.Thumbs.Get(ctx, src, f.Name(), f.SHA256, thumbs.Large)
		switch {
		case terr == nil:
			jpeg, rerr := os.ReadFile(tp)
			if rerr != nil {
				continue
			}
			faces, model, err = ix.Faces.Detect(ctx, jpeg)
			if err != nil {
				if errors.Is(err, ErrUnavailable) || ctx.Err() != nil {
					break
				}
				// A picture the service cannot read has no faces to show.
				ix.Log.Warn("people: cannot look for faces", "file", f.Path, "err", err)
				err = nil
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
		if serr := ix.Index.SetFaces(ctx, f.SHA256, model, faces, time.Now()); serr != nil {
			err = serr
			break
		}
		scanned++
		found += len(faces)
		ix.setFaceProgress(len(todo) - scanned)
	}
	left = len(todo) - scanned
	// Group what was found, also after a stop: the faces are stored.
	cctx := context.WithoutCancel(ctx)
	made, attached, cerr := ix.Index.GroupFaces(cctx)
	if cerr != nil {
		ix.Log.Warn("people: cannot group the faces", "err", cerr)
	}
	if scanned > 0 || made > 0 || attached > 0 {
		ix.Log.Info("people: looked for faces", "pictures", scanned, "faces", found, "newPeople", made, "added", attached, "left", left)
	}
	if err == nil {
		err = cerr
	}
	return scanned, left, err
}

func (ix *Indexer) setFaceProgress(left int) {
	ix.mu.Lock()
	ix.facesLeft = left
	ix.mu.Unlock()
}

// FacesLeft is how many pictures the face service has still to look at.
func (ix *Indexer) FacesLeft() int {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	return ix.facesLeft
}
