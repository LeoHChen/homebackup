package search

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/LeoHChen/homebackup/internal/catalog"
	"github.com/LeoHChen/homebackup/internal/engine"
	"github.com/LeoHChen/homebackup/internal/meta"
	"github.com/LeoHChen/homebackup/internal/thumbs"
)

// Indexer describes every photo and video the catalog knows and keeps the
// Index up to date as files arrive.
type Indexer struct {
	Index  *Index
	LLM    *Client
	Thumbs *thumbs.Generator
	Engine *engine.Engine
	Log    *slog.Logger
	// Workers is how many files are described at once (default 2).
	Workers int
	// Service gives the library, for asking the model where pictures were
	// taken that do not say so and for finding the people in them. Without
	// it neither is done.
	Service *Service
	// NoPlaceGuesses leaves pictures without a place as they are.
	NoPlaceGuesses bool
	// Faces is the face service, for finding the people in pictures.
	// Without it that is not done.
	Faces *FaceClient
	// Pictures is the picture model service, for searching by how pictures
	// look (pictures.go). Without it pictures are found by their captions.
	Pictures *PictureClient

	mu           sync.Mutex
	cursors      map[string]int64
	progress     Progress
	facesLeft    int
	facesAway    bool // the face service could not be reached last time
	picturesLeft int
	picturesAway bool // the picture service could not be reached last time
}

// Progress is the indexer's state, for the dashboard.
type Progress struct {
	// Running is true while a pass is describing files.
	Running bool `json:"running"`
	// Pending is how many files the current pass still has to describe.
	Pending int `json:"pending"`
	// LastError is why the last pass stopped early, if it did.
	LastError string `json:"lastError,omitempty"`
}

// Progress returns the current state.
func (ix *Indexer) Progress() Progress {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	return ix.progress
}

func (ix *Indexer) setProgress(fn func(*Progress)) {
	ix.mu.Lock()
	fn(&ix.progress)
	ix.mu.Unlock()
}

// Run describes files until ctx is done: one pass, then a look for new
// files every minute. When the model server is away it waits and retries.
// Faces and the pictures' numbers come from services of their own, so they
// are done alongside (runLooks) and never wait for a long pass to end.
func (ix *Indexer) Run(ctx context.Context) {
	var looks sync.WaitGroup
	looks.Add(1)
	go func() {
		defer looks.Done()
		ix.runLooks(ctx)
	}()
	defer looks.Wait()
	for {
		wait := time.Minute
		if _, err := ix.Pass(ctx); err != nil {
			if ctx.Err() != nil {
				return
			}
			ix.Log.Warn("photo index: pass stopped, will retry", "err", err)
			wait = 5 * time.Minute
		} else {
			if _, err := ix.Categorize(ctx); err != nil && ctx.Err() == nil {
				// The Explore page then shows fewer groups; search is unaffected.
				ix.Log.Warn("photo index: cannot sort tags into categories, will retry", "err", err)
			}
			if _, err := ix.Reembed(ctx); err != nil && ctx.Err() == nil {
				ix.Log.Warn("photo index: cannot refresh embeddings, will retry", "err", err)
			}
			if _, err := ix.JudgePairs(ctx); err != nil && ctx.Err() == nil {
				// Those pictures stay unstacked until the model has seen them.
				ix.Log.Warn("photo index: cannot compare similar pictures, will retry", "err", err)
			}
			if n, err := ix.GuessPlaces(ctx); err != nil && ctx.Err() == nil {
				// Those pictures stay without a place until the model answers.
				ix.Log.Warn("photo index: cannot ask where pictures were taken, will retry", "err", err)
			} else if n == guessBatch {
				wait = time.Second // more to ask about, after a look for new pictures
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// runLooks sends pictures to the face and picture services until ctx is
// done: a batch of each, then the next at once while some are left, or a
// look for new pictures every minute. It works whether or not the model
// server is there, and while a pass is describing.
func (ix *Indexer) runLooks(ctx context.Context) {
	for {
		wait := time.Minute
		if ix.lookOnce(ctx) {
			wait = time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// lookOnce sends one batch to the face service and one to the picture
// service. It reports whether either has more to do now.
func (ix *Indexer) lookOnce(ctx context.Context) (more bool) {
	if n, left, err := ix.ScanFaces(ctx); err != nil && ctx.Err() == nil {
		if !errors.Is(err, ErrUnavailable) || !ix.facesAway {
			ix.Log.Warn("people: cannot look for faces, will retry", "err", err)
		}
		ix.facesAway = errors.Is(err, ErrUnavailable)
	} else {
		ix.facesAway = false
		more = more || n > 0 && left > 0
	}
	if n, left, err := ix.EmbedPictures(ctx); err != nil && ctx.Err() == nil {
		if !errors.Is(err, ErrUnavailable) || !ix.picturesAway {
			ix.Log.Warn("picture search: cannot look at pictures, will retry", "err", err)
		}
		ix.picturesAway = errors.Is(err, ErrUnavailable)
	} else {
		ix.picturesAway = false
		more = more || n > 0 && left > 0
	}
	return more
}

// Pass describes every file changed since the last completed pass and
// returns how many it described. It stops early with ErrUnavailable when
// the model server cannot be reached; the next pass picks up from there.
func (ix *Indexer) Pass(ctx context.Context) (int, error) {
	todo, needMeta, cursors, err := ix.scan(ctx)
	if err != nil {
		return 0, err
	}
	if err := ix.readMeta(ctx, needMeta); err != nil {
		return 0, err
	}
	if len(todo) == 0 {
		ix.commit(cursors)
		return 0, nil
	}
	ix.Log.Info("photo index: describing", "files", len(todo))
	var pending atomic.Int64
	pending.Store(int64(len(todo)))
	ix.setProgress(func(p *Progress) { p.Running, p.Pending = true, len(todo) })
	defer ix.setProgress(func(p *Progress) { p.Running, p.Pending = false, int(pending.Load()) })

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	jobs := make(chan catalog.File)
	var described atomic.Int64
	var wg sync.WaitGroup
	for range max(1, ix.Workers) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for f := range jobs {
				ok, err := ix.describe(ctx, f)
				if err != nil {
					cancel(err)
					continue
				}
				left := pending.Add(-1)
				ix.setProgress(func(p *Progress) { p.Pending = int(left) })
				if ok {
					if n := described.Add(1); n%100 == 0 {
						ix.Log.Info("photo index: progress", "described", n, "left", left)
					}
				}
			}
		}()
	}
feed:
	for _, f := range todo {
		select {
		case jobs <- f:
		case <-ctx.Done():
			break feed
		}
	}
	close(jobs)
	wg.Wait()
	n := int(described.Load())
	if err := context.Cause(ctx); err != nil {
		ix.setProgress(func(p *Progress) { p.LastError = err.Error() })
		return n, err
	}
	ix.commit(cursors)
	ix.setProgress(func(p *Progress) { p.LastError = "" })
	ix.Log.Info("photo index: pass done", "described", n)
	return n, nil
}

func (ix *Indexer) commit(cursors map[string]int64) {
	ix.mu.Lock()
	ix.cursors = cursors
	ix.mu.Unlock()
}

// scan lists the files that still need a description (todo) or whose own
// facts have not been read (needMeta), and the change-feed position of each
// source once that is done.
func (ix *Indexer) scan(ctx context.Context) (todo, needMeta []catalog.File, _ map[string]int64, _ error) {
	ix.mu.Lock()
	cursors := map[string]int64{}
	for k, v := range ix.cursors {
		cursors[k] = v
	}
	ix.mu.Unlock()
	infos, err := ix.Engine.Sources(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	metaVer, err := ix.Index.MetaVersions(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	queued := map[string]bool{}
	for _, si := range infos {
		for {
			chs, more, err := ix.Engine.Catalog.Changes(ctx, si.ID, cursors[si.ID], 500)
			if err != nil {
				return nil, nil, nil, err
			}
			for _, c := range chs {
				cursors[si.ID] = c.Seq
				f := c.File
				kind := thumbs.Kind(f.Name())
				if c.Removed || f.IsDir || f.DeletedAt != nil || kind == "" || f.SHA256 == "" || queued[f.SHA256] || skipPath(f.Path) {
					continue
				}
				done, err := ix.Index.Done(ctx, f.SHA256)
				if err != nil {
					return nil, nil, nil, err
				}
				stale := metaVer[f.SHA256] < metaVersion
				if done && !stale {
					continue
				}
				if kind == "video" {
					// The video half of a Live Photo shows what its still
					// shows, and is shown with it.
					if live, err := ix.livePhotoVideo(ctx, f); err != nil {
						return nil, nil, nil, err
					} else if live {
						continue
					}
				}
				queued[f.SHA256] = true
				if stale {
					needMeta = append(needMeta, f)
				}
				if !done {
					todo = append(todo, f)
				}
			}
			if !more {
				break
			}
		}
	}
	return todo, needMeta, cursors, nil
}

// fileMeta reads what a file says about itself and how its thumbnail
// looks. What cannot be read stays unset. old is what was known before.
func (ix *Indexer) fileMeta(ctx context.Context, f catalog.File, src string, old *Meta) Meta {
	kind := thumbs.Kind(f.Name())
	m := Meta{Bytes: f.Size, Video: kind == "video"}
	if in, err := meta.Read(src); err == nil {
		m.Taken, m.HasZone, m.ZoneMin = in.Taken, in.HasZone, in.ZoneMin
		m.HasGPS, m.Lat, m.Lon = in.HasGPS, in.Lat, in.Lon
		m.Make, m.Model = in.Make, in.Model
		m.Width, m.Height, m.Duration = in.Width, in.Height, in.Duration
	}
	if old != nil && len(old.Look) > 0 {
		m.Look = old.Look // made from the same content
		return m
	}
	// A photo's look is compared with its neighbours', so it comes from the
	// grid thumbnail every time. A video's is only its colours, taken from
	// the frame the model looks at.
	size := thumbs.Small
	if m.Video {
		size = thumbs.Large
	}
	if tp, err := ix.Thumbs.Get(ctx, src, f.Name(), f.SHA256, size); err == nil {
		if l, err := Look(tp); err == nil {
			m.Look = l
		}
	}
	return m
}

// readMeta reads the facts of files that are new, or were read by an older
// version. No model is involved.
func (ix *Indexer) readMeta(ctx context.Context, files []catalog.File) error {
	if len(files) == 0 {
		return nil
	}
	if len(files) > 50 {
		ix.Log.Info("photo index: reading dates, places, and cameras", "files", len(files))
	}
	for i, f := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		src, err := ix.Engine.Store.DataPath(f.Source, f.Path)
		if err != nil {
			continue
		}
		var old *Meta
		if m, ok, err := ix.Index.metaRow(ctx, f.SHA256); err != nil {
			return err
		} else if ok {
			old = &m
		}
		if err := ix.Index.SetMeta(ctx, f.SHA256, ix.fileMeta(ctx, f, src, old)); err != nil {
			return err
		}
		if (i+1)%2000 == 0 {
			ix.Log.Info("photo index: reading dates, places, and cameras", "done", i+1, "of", len(files))
		}
	}
	if len(files) > 50 {
		ix.Log.Info("photo index: dates, places, and cameras read", "files", len(files))
	}
	return nil
}

func (ix *Indexer) livePhotoVideo(ctx context.Context, f catalog.File) (bool, error) {
	sibs, err := ix.Engine.Catalog.LiveSiblings(ctx, f.Source, f.Path)
	if err != nil {
		return false, err
	}
	for _, s := range sibs {
		if thumbs.Kind(s.Name()) == "photo" {
			return true, nil
		}
	}
	return false, nil
}

// skipPath reports whether a file is an application's internal copy rather
// than one of the user's pictures: anything in a hidden folder, and the
// thumbnails and caches inside a Photos library (its originals are kept).
func skipPath(p string) bool {
	segs := strings.Split(p, "/")
	for i, s := range segs {
		if strings.HasPrefix(s, ".") {
			return true
		}
		if strings.HasSuffix(strings.ToLower(s), ".photoslibrary") && i < len(segs)-1 {
			for _, rest := range segs[i+1:] {
				if rest == "originals" || rest == "Masters" {
					return false
				}
			}
			return true
		}
	}
	return false
}

// describe indexes one file. It returns false, nil when the file was
// skipped or recorded as failed, and an error only when the whole pass
// should stop (model server away, or shutting down).
func (ix *Indexer) describe(ctx context.Context, f catalog.File) (bool, error) {
	fail := func(cause error, permanent bool) (bool, error) {
		ix.Log.Warn("photo index: cannot describe", "file", f.Path, "err", cause)
		return false, ix.Index.Fail(ctx, f.SHA256, cause, permanent, time.Now())
	}
	// A pass over a large library takes hours. Another indexer (the server,
	// or homebackupd index) may have described this file since the scan.
	if done, err := ix.Index.Done(ctx, f.SHA256); err != nil || done {
		return false, err
	}
	src, err := ix.Engine.Store.DataPath(f.Source, f.Path)
	if err != nil {
		return false, nil
	}
	// The preview-size thumbnail is what the model looks at: it handles
	// HEIC, RAW, and video frames, and is cached for the dashboard too.
	tp, err := ix.Thumbs.Get(ctx, src, f.Name(), f.SHA256, thumbs.Large)
	switch {
	case errors.Is(err, thumbs.ErrUnsupported):
		return fail(err, true)
	case errors.Is(err, os.ErrNotExist):
		return false, nil // moved or deleted since the scan
	case err != nil:
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		return fail(err, false)
	}
	jpeg, err := os.ReadFile(tp)
	if err != nil {
		return fail(err, false)
	}
	labels, err := ix.LLM.Describe(ctx, jpeg)
	if err != nil {
		if errors.Is(err, ErrUnavailable) || ctx.Err() != nil {
			return false, err
		}
		return fail(err, false)
	}
	vecs, err := ix.LLM.EmbedDocs(ctx, []string{docText(labels)})
	if err != nil {
		if errors.Is(err, ErrUnavailable) || ctx.Err() != nil {
			return false, err
		}
		return fail(err, false)
	}
	return true, ix.Index.Put(ctx, Entry{
		SHA256: f.SHA256, Labels: labels, VisionModel: ix.LLM.VisionModel, EmbedModel: ix.LLM.EmbedModel,
		Embedding: vecs[0], IndexedAt: time.Now(),
	})
}

// textIsContent reports whether the text in a picture of this kind is what
// the picture is about.
func textIsContent(kind string) bool { return kind == "document" || kind == "screenshot" }

// docText is the text that represents an item for embedding.
func docText(l Labels) string {
	var b strings.Builder
	b.WriteString(l.Caption)
	if len(l.Tags) > 0 {
		b.WriteString("\nTags: " + strings.Join(l.Tags, ", "))
	}
	// Text read off a document or a screenshot is what it is about. Text
	// that happens to be in a photo (a sign, a shirt) is not, and would pull
	// the photo towards searches for that word; it stays findable by keyword.
	if l.Text != "" && textIsContent(l.Kind) {
		b.WriteString("\nText in the image: " + truncate(l.Text, 500))
	}
	return b.String()
}

// JudgePairs shows the vision model every pair of neighbouring pictures
// that might be retakes of one shot and has not been judged, and stores its
// verdicts. Stacks are built from them. It returns how many pairs it judged.
func (ix *Indexer) JudgePairs(ctx context.Context) (int, error) {
	done := 0
	for {
		pairs, err := ix.Index.PairsToJudge(ctx, 500)
		if err != nil || len(pairs) == 0 {
			if done > 0 {
				ix.Log.Info("photo index: compared similar pictures", "pairs", done)
			}
			return done, err
		}
		if done == 0 {
			ix.Log.Info("photo index: comparing pictures taken moments apart")
		}
		shas := make([]string, 0, 2*len(pairs))
		for _, p := range pairs {
			shas = append(shas, p.A, p.B)
		}
		files, err := ix.Engine.Catalog.LiveFilesBySHA256(ctx, shas)
		if err != nil {
			return done, err
		}
		thumb := func(sha string) []byte {
			fs := files[sha]
			if len(fs) == 0 {
				return nil
			}
			src, err := ix.Engine.Store.DataPath(fs[0].Source, fs[0].Path)
			if err != nil {
				return nil
			}
			tp, err := ix.Thumbs.Get(ctx, src, fs[0].Name(), sha, thumbs.Small)
			if err != nil {
				return nil
			}
			b, _ := os.ReadFile(tp)
			return b
		}
		for _, p := range pairs {
			if err := ctx.Err(); err != nil {
				return done, err
			}
			a, b := thumb(p.A), thumb(p.B)
			same := false
			if a != nil && b != nil {
				if same, err = ix.LLM.SameShot(ctx, a, b); err != nil {
					if errors.Is(err, ErrUnavailable) || ctx.Err() != nil {
						return done, err
					}
					// The model could not say: leave them apart rather than ask forever.
					ix.Log.Warn("photo index: cannot compare two pictures", "err", err)
					same = false
				}
			}
			// A pair whose file is gone gets a "no" too, so it is not asked about again.
			if err := ix.Index.SetPairVerdict(ctx, p, same, ix.LLM.VisionModel); err != nil {
				return done, err
			}
			if done++; done%500 == 0 {
				ix.Log.Info("photo index: comparing similar pictures", "done", done)
			}
		}
	}
}

// Reembed recomputes the embedding of items whose embedded text was made by
// an older rule (see embedVersion). Only the embedding model is used; the
// descriptions stay as they are. It returns how many it recomputed.
func (ix *Indexer) Reembed(ctx context.Context) (int, error) {
	done := 0
	for {
		stale, err := ix.Index.StaleEmbeddings(ctx, 32)
		if err != nil || len(stale) == 0 {
			if done > 0 {
				ix.Log.Info("photo index: embeddings refreshed", "items", done)
			}
			return done, err
		}
		texts := make([]string, len(stale))
		for i, e := range stale {
			texts[i] = docText(e.Labels)
		}
		vecs, err := ix.LLM.EmbedDocs(ctx, texts)
		if err != nil {
			return done, err
		}
		for i, e := range stale {
			if err := ix.Index.SetEmbedding(ctx, e.SHA256, vecs[i], ix.LLM.EmbedModel); err != nil {
				return done, err
			}
		}
		done += len(stale)
	}
}
