package search

import (
	"context"
	"sort"
	"strings"
)

// Categories are the groups tags are sorted into for browsing, in display
// order. "other" tags appear only in the word cloud.
var Categories = []string{"people", "places", "nature", "food", "animals", "activities", "things", "documents", "other"}

func validCategory(c string) bool {
	for _, k := range Categories {
		if k == c {
			return true
		}
	}
	return false
}

// TagInfo is one tag with how many items carry it.
type TagInfo struct {
	Tag   string
	Count int
	// Covers are the content hashes of a few items that show the tag well,
	// best first. Several, because the file of one may be gone.
	Covers []string
	// Category is one of Categories, or "" when not sorted yet.
	Category string
}

// KindInfo counts the items of one kind ("screenshot", "document").
type KindInfo struct {
	Kind   string
	Count  int
	Covers []string
}

// Overview is what there is to browse: the most common tags and the kinds.
type Overview struct {
	Indexed int
	Tags    []TagInfo // most common first
	Kinds   []KindInfo
}

// coverChoices is how many cover candidates are kept per tile.
const coverChoices = 4

// Overview returns the n most common tags with cover pictures for each.
func (ix *Index) Overview(ctx context.Context, n int) (Overview, error) {
	snap, err := ix.snapshot(ctx)
	if err != nil {
		return Overview{}, err
	}
	cats, err := ix.TagCategories(ctx)
	if err != nil {
		return Overview{}, err
	}
	type cand struct {
		doc *doc
		pos int // where the tag stands in the item's tag list: earlier is more central
	}
	canon := canonicalTags(snap.docs)
	byTag := map[string][]cand{}
	kinds := map[string]*KindInfo{}
	for i := range snap.docs {
		d := &snap.docs[i]
		seen := map[string]bool{}
		for pos, t := range d.labels.Tags {
			if c, ok := canon[t]; ok {
				t = c
			}
			if !seen[t] {
				seen[t] = true
				byTag[t] = append(byTag[t], cand{d, pos})
			}
		}
		if k := d.labels.Kind; k == "screenshot" || k == "document" {
			ki := kinds[k]
			if ki == nil {
				ki = &KindInfo{Kind: k}
				kinds[k] = ki
			}
			ki.Count++
			if len(ki.Covers) < coverChoices {
				ki.Covers = append(ki.Covers, d.sha)
			}
		}
	}
	tags := make([]TagInfo, 0, len(byTag))
	for t, cs := range byTag {
		tags = append(tags, TagInfo{Tag: t, Count: len(cs), Category: cats[t]})
	}
	sort.Slice(tags, func(i, j int) bool {
		if tags[i].Count != tags[j].Count {
			return tags[i].Count > tags[j].Count
		}
		return tags[i].Tag < tags[j].Tag
	})
	if len(tags) > n {
		tags = tags[:n]
	}
	// Covers: a photo where the tag is central, and a different picture for
	// each tag where possible so the page is not rows of the same face.
	used := map[string]bool{}
	for i := range tags {
		cs := byTag[tags[i].Tag]
		sort.Slice(cs, func(a, b int) bool {
			pa, pb := cs[a].doc.labels.Kind == "photo", cs[b].doc.labels.Kind == "photo"
			if pa != pb {
				return pa
			}
			if cs[a].pos != cs[b].pos {
				return cs[a].pos < cs[b].pos
			}
			return cs[a].doc.sha < cs[b].doc.sha
		})
		// Unused pictures first, then the rest in case those files are gone.
		for _, pass := range []bool{false, true} {
			for _, c := range cs[:min(len(cs), 40)] {
				if used[c.doc.sha] == pass && len(tags[i].Covers) < coverChoices {
					tags[i].Covers = append(tags[i].Covers, c.doc.sha)
				}
			}
		}
		used[tags[i].Covers[0]] = true
	}
	out := Overview{Indexed: len(snap.docs), Tags: tags}
	for _, k := range []string{"screenshot", "document"} {
		if ki := kinds[k]; ki != nil {
			out.Kinds = append(out.Kinds, *ki)
		}
	}
	return out, nil
}

// canonicalTags maps the rarer of a singular and plural pair ("mountain",
// "mountains"; "outdoor", "outdoors") to the more common one, so they count
// and show as one tag.
func canonicalTags(docs []doc) map[string]string {
	counts := map[string]int{}
	for i := range docs {
		for _, t := range docs[i].labels.Tags {
			counts[t]++
		}
	}
	canon := map[string]string{}
	for t, n := range counts {
		if !strings.HasSuffix(t, "s") || len(t) < 4 {
			continue
		}
		base := strings.TrimSuffix(t, "s")
		if m, ok := counts[base]; ok {
			if m >= n {
				canon[t] = base
			} else {
				canon[base] = t
			}
		}
	}
	return canon
}

// TagMatcher uses the same singular and plural forms for Explore and albums.
func TagMatcher(tag string) func([]string) bool {
	tag = strings.ToLower(strings.TrimSpace(tag))
	forms := map[string]bool{tag: true, tag + "s": true}
	if strings.HasSuffix(tag, "s") && len(tag) >= 4 {
		forms[strings.TrimSuffix(tag, "s")] = true
	}
	return func(tags []string) bool {
		if tag == "" {
			return true
		}
		for _, t := range tags {
			if forms[t] {
				return true
			}
		}
		return false
	}
}

// WithTag returns every item that has this tag (in singular or plural), or
// (when kind is set) is of this kind, one per stack. The order is stable
// but not meaningful; callers sort by what they know about the files.
func (ix *Index) WithTag(ctx context.Context, tag, kind string) ([]Hit, error) {
	snap, err := ix.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	matches := TagMatcher(tag)
	var hits []Hit
	for i := range snap.docs {
		d := &snap.docs[i]
		if kind != "" && d.labels.Kind != kind {
			continue
		}
		if !matches(d.labels.Tags) {
			continue
		}
		hits = append(hits, hitOf(d, 0))
	}
	// One per stack: its cover when the cover matches too, else the first.
	at := map[string]int{}
	out := hits[:0]
	for _, h := range hits {
		if h.Stack == nil {
			out = append(out, h)
		} else if i, ok := at[h.Stack.ID]; !ok {
			at[h.Stack.ID] = len(out)
			out = append(out, h)
		} else if h.Stack.Cover {
			out[i] = h
		}
	}
	return out, nil
}

// TagCategories returns the category of every tag that has been sorted.
func (ix *Index) TagCategories(ctx context.Context) (map[string]string, error) {
	rows, err := ix.rd.QueryContext(ctx, `SELECT tag, category FROM tag_categories`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var t, c string
		if err := rows.Scan(&t, &c); err != nil {
			return nil, err
		}
		out[t] = c
	}
	return out, rows.Err()
}

// SetTagCategories stores the category of some tags.
func (ix *Index) SetTagCategories(ctx context.Context, cats map[string]string) error {
	tx, err := ix.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for t, c := range cats {
		if _, err := tx.ExecContext(ctx, `INSERT INTO tag_categories (tag, category) VALUES (?, ?)
			ON CONFLICT (tag) DO UPDATE SET category = excluded.category`, t, c); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// categorizeTop is how many of the most common tags are sorted into
// categories; rarer tags are not worth a place on the Explore page.
const categorizeTop = 300

// Categorize asks the model to sort the most common tags that have no
// category yet. It returns how many it sorted.
func (ix *Indexer) Categorize(ctx context.Context) (int, error) {
	ov, err := ix.Index.Overview(ctx, categorizeTop)
	if err != nil {
		return 0, err
	}
	var todo []string
	for _, t := range ov.Tags {
		if t.Category == "" && t.Count >= 2 {
			todo = append(todo, t.Tag)
		}
	}
	done := 0
	for len(todo) > 0 {
		batch := todo[:min(len(todo), 100)]
		todo = todo[len(batch):]
		got, err := ix.LLM.Categorize(ctx, batch)
		if err != nil {
			return done, err
		}
		cats := map[string]string{}
		for _, t := range batch {
			c := got[t]
			if !validCategory(c) {
				c = "other" // so it is not asked about again
			}
			cats[t] = c
		}
		if err := ix.Index.SetTagCategories(ctx, cats); err != nil {
			return done, err
		}
		done += len(batch)
	}
	if done > 0 {
		ix.Log.Info("photo index: sorted tags into categories", "tags", done)
	}
	return done, nil
}
