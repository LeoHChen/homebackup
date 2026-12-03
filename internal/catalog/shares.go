package catalog

import (
	"context"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// A share is a read-only album behind an unguessable link: a fixed list of
// files, optionally limited by an expiry time, a PIN, and the e-mail
// addresses allowed to open it. Shares are not derived data: they live in
// the catalog and are backed up with it.
const sharesSchema = `
CREATE TABLE IF NOT EXISTS shares (
	id             TEXT PRIMARY KEY,
	title          TEXT NOT NULL,
	created_at     INTEGER NOT NULL,
	created_by     TEXT NOT NULL DEFAULT '',
	expires_at     INTEGER,
	revoked_at     INTEGER,
	pin_salt       TEXT NOT NULL DEFAULT '',
	pin_hash       TEXT NOT NULL DEFAULT '',
	emails         TEXT NOT NULL DEFAULT '[]',
	allow_download INTEGER NOT NULL DEFAULT 0,
	views          INTEGER NOT NULL DEFAULT 0,
	last_view      INTEGER,
	pin_failures   INTEGER NOT NULL DEFAULT 0,
	locked_until   INTEGER
);
CREATE TABLE IF NOT EXISTS share_items (
	share_id TEXT NOT NULL REFERENCES shares (id) ON DELETE CASCADE,
	file_id  INTEGER NOT NULL,
	pos      INTEGER NOT NULL,
	PRIMARY KEY (share_id, file_id)
);
CREATE TABLE IF NOT EXISTS share_views (
	id       INTEGER PRIMARY KEY,
	share_id TEXT NOT NULL REFERENCES shares (id) ON DELETE CASCADE,
	at       INTEGER NOT NULL,
	email    TEXT NOT NULL DEFAULT '',
	addr     TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS share_views_share ON share_views (share_id, at);
`

// Share is a shared album.
type Share struct {
	ID        string
	Title     string
	CreatedAt time.Time
	// CreatedBy is the device that made it ("" for the admin token).
	CreatedBy string
	ExpiresAt *time.Time
	RevokedAt *time.Time
	// HasPIN is true when viewers must enter a PIN.
	HasPIN bool
	// Emails are the addresses allowed to open the share, in lower case.
	// Empty means anyone with the link.
	Emails        []string
	AllowDownload bool
	Items         int
	Views         int64
	LastView      *time.Time

	pinSalt, pinHash string
}

// PINVersion changes when the PIN does, so sessions unlocked with an old
// PIN stop working.
func (s Share) PINVersion() string { return s.pinHash }

// Open reports whether the share can be viewed at now: not revoked, not expired.
func (s Share) Open(now time.Time) bool {
	return s.RevokedAt == nil && (s.ExpiresAt == nil || now.Before(*s.ExpiresAt))
}

// AllowsEmail reports whether email may open the share.
func (s Share) AllowsEmail(email string) bool {
	if len(s.Emails) == 0 {
		return true
	}
	email = strings.ToLower(strings.TrimSpace(email))
	for _, e := range s.Emails {
		if e == email && email != "" {
			return true
		}
	}
	return false
}

// ShareView is one opening of a share.
type ShareView struct {
	At    time.Time
	Email string
	Addr  string
}

// shareAlphabet leaves out characters that are easy to confuse when a link
// is read aloud or typed (0/O, 1/l/I).
const shareAlphabet = "23456789abcdefghijkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ"

// shareIDLen gives about 69 bits: not guessable, still short.
const shareIDLen = 12

func newShareID() (string, error) {
	b := make([]byte, shareIDLen)
	// Rejection sampling keeps every character equally likely.
	for i := 0; i < shareIDLen; {
		var r [1]byte
		if _, err := rand.Read(r[:]); err != nil {
			return "", err
		}
		if int(r[0]) < 256-256%len(shareAlphabet) {
			b[i] = shareAlphabet[int(r[0])%len(shareAlphabet)]
			i++
		}
	}
	return string(b), nil
}

const pinIterations = 100_000

func hashPIN(pin, salt string) (string, error) {
	k, err := pbkdf2.Key(sha256.New, pin, []byte(salt), pinIterations, 32)
	return hex.EncodeToString(k), err
}

// Lockout: a PIN is short, so guessing must be slow. After pinMaxFailures
// wrong PINs in a row the share accepts none for pinLockout.
const (
	pinMaxFailures = 5
	pinLockout     = 15 * time.Minute
)

// CreateShare stores a new share of the given files (in that order) and
// returns it with its ID. pin may be empty.
func (c *Catalog) CreateShare(ctx context.Context, s Share, pin string, fileIDs []int64, now time.Time) (Share, error) {
	if len(fileIDs) == 0 {
		return Share{}, errors.New("a share needs at least one file")
	}
	id, err := newShareID()
	if err != nil {
		return Share{}, err
	}
	s.ID, s.CreatedAt = id, now.UTC()
	if pin != "" {
		if s.pinSalt, err = randomHex(16); err != nil {
			return Share{}, err
		}
		if s.pinHash, err = hashPIN(pin, s.pinSalt); err != nil {
			return Share{}, err
		}
	}
	emails := []string{}
	seen := map[string]bool{}
	for _, e := range s.Emails {
		if e = strings.ToLower(strings.TrimSpace(e)); e != "" && !seen[e] {
			seen[e] = true
			emails = append(emails, e)
		}
	}
	ej, _ := json.Marshal(emails)
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return Share{}, err
	}
	defer tx.Rollback()
	var exp any
	if s.ExpiresAt != nil {
		exp = ns(*s.ExpiresAt)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO shares (id, title, created_at, created_by, expires_at, pin_salt, pin_hash, emails, allow_download)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, id, s.Title, ns(now), s.CreatedBy, exp, s.pinSalt, s.pinHash, string(ej), s.AllowDownload); err != nil {
		return Share{}, err
	}
	added := map[int64]bool{}
	for _, fid := range fileIDs {
		if added[fid] {
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO share_items (share_id, file_id, pos) VALUES (?, ?, ?)`, id, fid, len(added)); err != nil {
			return Share{}, err
		}
		added[fid] = true
	}
	if err := tx.Commit(); err != nil {
		return Share{}, err
	}
	return c.GetShare(ctx, id)
}

const shareCols = `s.id, s.title, s.created_at, s.created_by, s.expires_at, s.revoked_at, s.pin_salt, s.pin_hash, s.emails,
	s.allow_download, s.views, s.last_view,
	(SELECT COUNT(*) FROM share_items i JOIN files f ON f.id = i.file_id WHERE i.share_id = s.id AND f.deleted_at IS NULL AND f.is_dir = 0)`

func scanShare(r scanner) (Share, error) {
	var s Share
	var created int64
	var exp, rev, last sql.NullInt64
	var emails string
	err := r.Scan(&s.ID, &s.Title, &created, &s.CreatedBy, &exp, &rev, &s.pinSalt, &s.pinHash, &emails, &s.AllowDownload, &s.Views, &last, &s.Items)
	if errors.Is(err, sql.ErrNoRows) {
		return Share{}, ErrNotFound
	}
	if err != nil {
		return Share{}, err
	}
	s.CreatedAt, s.ExpiresAt, s.RevokedAt, s.LastView = fromNS(created), fromNullNS(exp), fromNullNS(rev), fromNullNS(last)
	s.HasPIN = s.pinHash != ""
	_ = json.Unmarshal([]byte(emails), &s.Emails)
	return s, nil
}

// GetShare returns a share by ID.
func (c *Catalog) GetShare(ctx context.Context, id string) (Share, error) {
	return scanShare(c.rd.QueryRowContext(ctx, `SELECT `+shareCols+` FROM shares s WHERE s.id = ?`, id))
}

// ListShares returns all shares, newest first.
func (c *Catalog) ListShares(ctx context.Context) ([]Share, error) {
	rows, err := c.rd.QueryContext(ctx, `SELECT `+shareCols+` FROM shares s ORDER BY s.created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Share
	for rows.Next() {
		s, err := scanShare(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// RevokeShare closes a share for good; its link stops working at once.
func (c *Catalog) RevokeShare(ctx context.Context, id string, now time.Time) error {
	res, err := c.db.ExecContext(ctx, `UPDATE shares SET revoked_at = COALESCE(revoked_at, ?) WHERE id = ?`, ns(now), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ShareFiles returns the files of a share that still exist, in share order.
func (c *Catalog) ShareFiles(ctx context.Context, id string) ([]File, error) {
	return c.queryFiles(ctx, `SELECT `+prefixed("f", fileCols)+` FROM share_items i JOIN files f ON f.id = i.file_id
		WHERE i.share_id = ? AND f.deleted_at IS NULL AND f.is_dir = 0 ORDER BY i.pos`, id)
}

// ShareFile returns one file if it is part of the share and still exists.
func (c *Catalog) ShareFile(ctx context.Context, id string, fileID int64) (File, error) {
	return scanFile(c.rd.QueryRowContext(ctx, `SELECT `+prefixed("f", fileCols)+` FROM share_items i JOIN files f ON f.id = i.file_id
		WHERE i.share_id = ? AND i.file_id = ? AND f.deleted_at IS NULL AND f.is_dir = 0`, id, fileID))
}

func prefixed(alias, cols string) string {
	parts := strings.Split(cols, ", ")
	for i, p := range parts {
		parts[i] = alias + "." + p
	}
	return strings.Join(parts, ", ")
}

// ErrShareLocked is returned while a share refuses PINs after too many wrong ones.
var ErrShareLocked = errors.New("too many wrong PINs; try again later")

// CheckSharePIN reports whether pin opens the share, counting failures.
func (c *Catalog) CheckSharePIN(ctx context.Context, id, pin string, now time.Time) (bool, error) {
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var salt, hash string
	var failures int
	var locked sql.NullInt64
	err = tx.QueryRowContext(ctx, `SELECT pin_salt, pin_hash, pin_failures, locked_until FROM shares WHERE id = ?`, id).Scan(&salt, &hash, &failures, &locked)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrNotFound
	}
	if err != nil {
		return false, err
	}
	if locked.Valid && now.Before(fromNS(locked.Int64)) {
		return false, ErrShareLocked
	}
	got, err := hashPIN(pin, salt)
	if err != nil {
		return false, err
	}
	ok := hash != "" && subtle.ConstantTimeCompare([]byte(got), []byte(hash)) == 1
	switch {
	case ok:
		_, err = tx.ExecContext(ctx, `UPDATE shares SET pin_failures = 0, locked_until = NULL WHERE id = ?`, id)
	case failures+1 >= pinMaxFailures:
		_, err = tx.ExecContext(ctx, `UPDATE shares SET pin_failures = 0, locked_until = ? WHERE id = ?`, ns(now.Add(pinLockout)), id)
	default:
		_, err = tx.ExecContext(ctx, `UPDATE shares SET pin_failures = pin_failures + 1 WHERE id = ?`, id)
	}
	if err != nil {
		return false, err
	}
	return ok, tx.Commit()
}

// RecordShareView notes that a share was opened.
func (c *Catalog) RecordShareView(ctx context.Context, id, email, addr string, now time.Time) error {
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO share_views (share_id, at, email, addr) VALUES (?, ?, ?, ?)`, id, ns(now), email, addr); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE shares SET views = views + 1, last_view = ? WHERE id = ?`, ns(now), id); err != nil {
		return err
	}
	return tx.Commit()
}

// ShareViews returns the most recent openings of a share, newest first.
func (c *Catalog) ShareViews(ctx context.Context, id string, limit int) ([]ShareView, error) {
	rows, err := c.rd.QueryContext(ctx, `SELECT at, email, addr FROM share_views WHERE share_id = ? ORDER BY at DESC, id DESC LIMIT ?`, id, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ShareView
	for rows.Next() {
		var v ShareView
		var at int64
		if err := rows.Scan(&at, &v.Email, &v.Addr); err != nil {
			return nil, err
		}
		v.At = fromNS(at)
		out = append(out, v)
	}
	return out, rows.Err()
}
