package catalog

import (
	"context"
	"encoding/json"
	"strings"
)

const searchFeedbackSchema = `
CREATE TABLE IF NOT EXISTS search_feedback (
	query_key TEXT NOT NULL,
	sha256 TEXT NOT NULL,
	example TEXT NOT NULL,
	PRIMARY KEY (query_key, sha256)
);`

// SearchFeedback records exactly what the owner judged, even if captions are rebuilt later.
type SearchFeedback struct {
	Query       string   `json:"query"`
	SHA256      string   `json:"sha256"`
	Rating      string   `json:"rating"`
	Reason      string   `json:"reason,omitempty"`
	Caption     string   `json:"caption"`
	Tags        []string `json:"tags,omitempty"`
	VisionModel string   `json:"visionModel,omitempty"`
	EmbedModel  string   `json:"embedModel,omitempty"`
	Rank        int      `json:"rank,omitempty"`
	Mode        string   `json:"mode,omitempty"`
	Version     string   `json:"serverVersion,omitempty"`
}

func queryKey(q string) string { return strings.ToLower(strings.Join(strings.Fields(q), " ")) }

func (c *Catalog) SetSearchFeedback(ctx context.Context, v SearchFeedback) error {
	key := queryKey(v.Query)
	if v.Rating == "" {
		_, err := c.db.ExecContext(ctx, "DELETE FROM search_feedback WHERE query_key=? AND sha256=?", key, v.SHA256)
		return err
	}
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = c.db.ExecContext(ctx, `INSERT INTO search_feedback(query_key,sha256,example) VALUES(?,?,?)
	ON CONFLICT(query_key,sha256) DO UPDATE SET example=excluded.example`, key, v.SHA256, string(data))
	return err
}

func (c *Catalog) SearchFeedback(ctx context.Context, q string) ([]SearchFeedback, error) {
	sql := "SELECT example FROM search_feedback"
	var args []any
	if q != "" {
		sql += " WHERE query_key=?"
		args = append(args, queryKey(q))
	}
	rows, err := c.rd.QueryContext(ctx, sql+" ORDER BY query_key,sha256", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SearchFeedback
	for rows.Next() {
		var raw string
		var v SearchFeedback
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(raw), &v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
