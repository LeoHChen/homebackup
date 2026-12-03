package catalog

import (
	"context"
	"database/sql"
	"errors"
)

// Album membership follows the content across moves, copies, trash and restore.
const albumsSchema = `
CREATE TABLE IF NOT EXISTS albums (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	title TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS album_items (
	album_id INTEGER NOT NULL REFERENCES albums(id) ON DELETE CASCADE,
	sha256 TEXT NOT NULL,
	PRIMARY KEY (album_id, sha256)
);`

type Album struct {
	ID     int64
	Title  string
	Hashes []string
}

// Albums returns the named album or, for id zero, all manual albums.
func (c *Catalog) Albums(ctx context.Context, id int64) ([]Album, error) {
	query := `SELECT a.id, a.title, i.sha256 FROM albums a LEFT JOIN album_items i ON i.album_id = a.id`
	var args []any
	if id != 0 {
		query += " WHERE a.id = ?"
		args = append(args, id)
	}
	rows, err := c.rd.QueryContext(ctx, query+" ORDER BY a.id", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Album
	for rows.Next() {
		var a Album
		var hash sql.NullString
		if err := rows.Scan(&a.ID, &a.Title, &hash); err != nil {
			return nil, err
		}
		if len(out) == 0 || out[len(out)-1].ID != a.ID {
			out = append(out, a)
		}
		if hash.Valid {
			last := &out[len(out)-1]
			last.Hashes = append(last.Hashes, hash.String)
		}
	}
	return out, rows.Err()
}

// SaveAlbum applies the title and membership changes together. ID zero creates an album.
func (c *Catalog) SaveAlbum(ctx context.Context, id int64, title *string, add, remove []string) (int64, error) {
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if id == 0 {
		if title == nil {
			return 0, errors.New("album title required")
		}
		res, err := tx.ExecContext(ctx, "INSERT INTO albums (title) VALUES (?)", *title)
		if err != nil {
			return 0, err
		}
		id, err = res.LastInsertId()
		if err != nil {
			return 0, err
		}
	} else {
		var exists int
		err := tx.QueryRowContext(ctx, "SELECT 1 FROM albums WHERE id = ?", id).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return 0, ErrNotFound
		}
		if err != nil {
			return 0, err
		}
		if title != nil {
			if _, err := tx.ExecContext(ctx, "UPDATE albums SET title = ? WHERE id = ?", *title, id); err != nil {
				return 0, err
			}
		}
	}
	for _, sha := range add {
		if _, err := tx.ExecContext(ctx, "INSERT INTO album_items (album_id, sha256) VALUES (?, ?) ON CONFLICT DO NOTHING", id, sha); err != nil {
			return 0, err
		}
	}
	for _, sha := range remove {
		if _, err := tx.ExecContext(ctx, "DELETE FROM album_items WHERE album_id = ? AND sha256 = ?", id, sha); err != nil {
			return 0, err
		}
	}
	return id, tx.Commit()
}

func (c *Catalog) DeleteAlbum(ctx context.Context, id int64) error {
	res, err := c.db.ExecContext(ctx, "DELETE FROM albums WHERE id = ?", id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return ErrNotFound
	}
	return err
}
