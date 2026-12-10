package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strconv"
	"time"

	"github.com/LeoHChen/homebackup/internal/api"
	"github.com/LeoHChen/homebackup/internal/config"
	"github.com/LeoHChen/homebackup/internal/engine"
	"github.com/LeoHChen/homebackup/internal/search"
	"github.com/LeoHChen/homebackup/internal/thumbs"
)

func openPhotoSearch(ctx context.Context, sc *config.Search, eng *engine.Engine, thumbGen *thumbs.Generator, log *slog.Logger) (*api.Search, error) {
	idx, err := search.OpenIndexContext(ctx, filepath.Join(eng.Store.StateDir(), "search.db"))
	if err != nil {
		return nil, fmt.Errorf("open search index: %w", err)
	}
	llm := &search.Client{UsageIndex: idx, Endpoint: sc.Endpoint, APIKey: sc.APIKey, VisionModel: sc.VisionModel, EmbedModel: sc.EmbedModel}
	workers := sc.Workers
	if workers == 0 {
		workers = 2
	}
	svc := &search.Service{Index: idx, LLM: llm, Log: log, Engine: eng}
	ix := &search.Indexer{
		Index: idx, LLM: llm, Thumbs: thumbGen, Engine: eng, Log: log, Workers: workers, Service: svc,
		NoPlaceGuesses: sc.GuessPlaces != nil && !*sc.GuessPlaces,
	}
	if sc.Faces != "" {
		ix.Faces = search.NewFaceClient(sc.Faces)
		log.Info("people", "faceService", sc.Faces)
	}
	if sc.Pictures != "" {
		pc := search.NewPictureClient(sc.Pictures)
		ix.Pictures, svc.Pictures = pc, pc
		log.Info("picture search", "pictureService", sc.Pictures)
	}
	log.Info("photo search", "endpoint", sc.Endpoint, "vision", sc.VisionModel, "embed", sc.EmbedModel)
	return &api.Search{Service: svc, Indexer: ix}, nil
}

func runPhotoCommand(ctx context.Context, args []string, sc *config.Search, eng *engine.Engine, thumbGen *thumbs.Generator, log *slog.Logger) error {
	if args[0] == "place-check" && (sc == nil || sc.GuessPlaces != nil && !*sc.GuessPlaces) {
		return errors.New(`guessing places is not set up: it needs a "search" section in the configuration file, without "guessPlaces": false`)
	}
	if sc == nil {
		return errors.New(`photo search is not set up: add a "search" section to the configuration file`)
	}
	photos, err := openPhotoSearch(ctx, sc, eng, thumbGen, log)
	if err != nil {
		return err
	}
	defer photos.Service.Index.Close()

	switch args[0] {
	case "place-check":
		n := 100
		if len(args) == 2 {
			if n, err = strconv.Atoi(args[1]); err != nil || n < 1 {
				return errors.New("usage: homebackupd place-check [number of pictures]")
			}
		}
		return runPlaceCheck(ctx, photos.Indexer, n)
	case "search-check":
		return runSearchCheck(ctx, photos.Service, eng.Catalog, args[1])
	case "index":
		return runIndex(ctx, photos.Indexer, log)
	}
	return fmt.Errorf("unknown photo command %q", args[0])
}

// runPhotoSearch loads the library in the background and publishes the photo
// services only once they are ready. The server owns the published index.
func runPhotoSearch(ctx context.Context, sc *config.Search, eng *engine.Engine, thumbGen *thumbs.Generator, log *slog.Logger, publish func(*api.Search)) {
	for ctx.Err() == nil {
		photos, err := openPhotoSearch(ctx, sc, eng, thumbGen, log)
		if err == nil {
			if photos.Browser, err = search.NewBrowser(ctx, photos.Service); err == nil && ctx.Err() == nil {
				publish(photos)
				log.Info("photo index ready")
				done := make(chan struct{})
				go func() {
					defer close(done)
					photos.Browser.Run(ctx)
				}()
				photos.Indexer.Run(ctx)
				<-done
				return
			}
			photos.Service.Index.Close()
		}
		if ctx.Err() != nil {
			return
		}
		log.Warn("photo index unavailable, retrying in 30 seconds", "err", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(30 * time.Second):
		}
	}
}
