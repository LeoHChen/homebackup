package catalog

import "context"

// Totals is how much a source holds: live files, and files waiting in the trash.
type Totals struct {
	Files        int64
	Bytes        int64
	TrashedFiles int64
	TrashedBytes int64
}

// SourceTotals returns file counts and sizes per source. Folders are not counted.
//
// Counting reads every file's row, so the answer is remembered until the
// catalog changes: the server's status is asked for every minute by every
// app, and almost always nothing has changed.
func (c *Catalog) SourceTotals(ctx context.Context) (map[string]Totals, error) {
	seq, err := c.LatestSeq(ctx)
	if err != nil {
		return nil, err
	}
	c.totalsMu.Lock()
	if c.totals != nil && c.totalsSeq == seq {
		out := make(map[string]Totals, len(c.totals))
		for k, v := range c.totals {
			out[k] = v
		}
		c.totalsMu.Unlock()
		return out, nil
	}
	c.totalsMu.Unlock()
	out, err := c.countTotals(ctx)
	if err != nil {
		return nil, err
	}
	// Remember it only if nothing changed while counting.
	if after, err := c.LatestSeq(ctx); err == nil && after == seq {
		kept := make(map[string]Totals, len(out))
		for k, v := range out {
			kept[k] = v
		}
		c.totalsMu.Lock()
		c.totals, c.totalsSeq = kept, seq
		c.totalsMu.Unlock()
	}
	return out, nil
}

func (c *Catalog) countTotals(ctx context.Context) (map[string]Totals, error) {
	rows, err := c.rd.QueryContext(ctx, `SELECT source,
		COUNT(CASE WHEN deleted_at IS NULL THEN 1 END),
		COALESCE(SUM(CASE WHEN deleted_at IS NULL THEN size END), 0),
		COUNT(CASE WHEN deleted_at IS NOT NULL THEN 1 END),
		COALESCE(SUM(CASE WHEN deleted_at IS NOT NULL THEN size END), 0)
		FROM files WHERE is_dir = 0 GROUP BY source`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]Totals{}
	for rows.Next() {
		var src string
		var t Totals
		if err := rows.Scan(&src, &t.Files, &t.Bytes, &t.TrashedFiles, &t.TrashedBytes); err != nil {
			return nil, err
		}
		out[src] = t
	}
	return out, rows.Err()
}
