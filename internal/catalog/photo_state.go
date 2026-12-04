package catalog

import (
	"context"
)

// Owner choices live in the catalog alongside imported metadata. NULL leaves
// the choice to the source, so an explicit unstar survives another import.
const photoStateSchema = `
CREATE TABLE IF NOT EXISTS photo_state (
	sha256 TEXT PRIMARY KEY,
	favorite INTEGER,
	archived INTEGER,
	revision INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS photo_state_revision ON photo_state(revision);
`

type PhotoState struct {
	Favorite *bool
	Archived *bool
}

func (c *Catalog) PhotoStateRevision(ctx context.Context) (int64, error) {
	var n int64
	err := c.rd.QueryRowContext(ctx, "SELECT coalesce(max(revision), 0) FROM photo_state").Scan(&n)
	return n, err
}

func (c *Catalog) PhotoStates(ctx context.Context) (map[string]PhotoState, error) {
	rows, err := c.rd.QueryContext(ctx, "SELECT sha256, favorite, archived FROM photo_state")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]PhotoState)
	for rows.Next() {
		var hash string
		var state PhotoState
		if err := rows.Scan(&hash, &state.Favorite, &state.Archived); err != nil {
			return nil, err
		}
		out[hash] = state
	}
	return out, rows.Err()
}

// SetPhotoState applies a whole selection atomically and preserves fields
// the caller omitted. Retrying an identical edit leaves the revision alone.
func (c *Catalog) SetPhotoState(ctx context.Context, hashes []string, state PhotoState) error {
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var revision int64
	if err := tx.QueryRowContext(ctx, "SELECT coalesce(max(revision), 0) + 1 FROM photo_state").Scan(&revision); err != nil {
		return err
	}
	for _, sha := range hashes {
		_, err := tx.ExecContext(ctx, `INSERT INTO photo_state (sha256, favorite, archived, revision)
			VALUES (?, ?, ?, ?) ON CONFLICT(sha256) DO UPDATE SET
			favorite = coalesce(excluded.favorite, favorite), archived = coalesce(excluded.archived, archived),
			revision = excluded.revision
			WHERE (excluded.favorite IS NOT NULL AND excluded.favorite IS NOT favorite)
			   OR (excluded.archived IS NOT NULL AND excluded.archived IS NOT archived)`, sha, state.Favorite, state.Archived, revision)
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}
