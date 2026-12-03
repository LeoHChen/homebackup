// Command homebackupd is the homebackup server daemon.
package main

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	stdlog "log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/LeoHChen/homebackup/internal/api"
	"github.com/LeoHChen/homebackup/internal/catalog"
	"github.com/LeoHChen/homebackup/internal/cfaccess"
	"github.com/LeoHChen/homebackup/internal/config"
	"github.com/LeoHChen/homebackup/internal/discovery"
	"github.com/LeoHChen/homebackup/internal/engine"
	"github.com/LeoHChen/homebackup/internal/logbuf"
	"github.com/LeoHChen/homebackup/internal/search"
	"github.com/LeoHChen/homebackup/internal/sources"
	"github.com/LeoHChen/homebackup/internal/sources/gdrive"
	"github.com/LeoHChen/homebackup/internal/store"
	"github.com/LeoHChen/homebackup/internal/thumbs"
	"github.com/LeoHChen/homebackup/internal/tlsutil"
	"github.com/LeoHChen/homebackup/internal/web"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "homebackupd:", err)
		os.Exit(1)
	}
}

func run() error {
	cfgPath := flag.String("config", "homebackup.json", "path to the configuration file")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Println(version)
		return nil
	}

	// Recent log lines are kept in memory for the dashboard (GET /api/v1/log).
	recent := logbuf.New(2000)
	logOut := io.MultiWriter(os.Stderr, recent)
	log := slog.New(slog.NewTextHandler(logOut, nil))
	stdlog.SetOutput(logOut) // net/http reports TLS handshake errors here
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	st, err := store.Open(cfg.Root)
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}

	cat, err := catalog.Open(filepath.Join(st.StateDir(), "catalog.db"))
	if err != nil {
		return fmt.Errorf("open catalog: %w", err)
	}
	defer cat.Close()

	switch args := flag.Args(); {
	case len(args) == 0:
	case args[0] == "auth" && len(args) == 2:
		return runAuth(cfg, st.StateDir(), args[1])
	case args[0] == "pair" && len(args) == 1:
		code, err := cat.NewPairingCode(context.Background(), time.Now(), 10*time.Minute)
		if err != nil {
			return err
		}
		fmt.Printf("Pairing code: %s %s (valid for 10 minutes)\n", code[:3], code[3:])
		if cert, err := loadCert(cfg, st.StateDir()); err != nil {
			return err
		} else if cert != nil {
			fmt.Printf("Server key:   %s\n", tlsutil.ShortFingerprint(tlsutil.Fingerprint(*cert)))
			fmt.Println("Check that the app shows the same server key before you confirm.")
		}
		fmt.Println("Enter the code in the homebackup app on your iPhone or Mac, or in the")
		fmt.Printf("dashboard at %s to pair a web browser.\n", dashboardURL(cfg, cfg.TLSMode() != "off"))
		fmt.Println("Once one device is paired, it can issue codes for the others.")
		return nil
	case args[0] == "index" && len(args) == 1, args[0] == "search-check" && len(args) == 2, args[0] == "place-check" && len(args) <= 2:
		// Handled below, once the sources are registered.
	default:
		return fmt.Errorf("usage: homebackupd [-config file] [auth <source-id> | pair | index | search-check <file> | place-check [pictures]]")
	}

	eng := engine.New(st, cat, cfg.Retention, log)
	for _, sc := range cfg.Sources {
		src, err := sources.New(context.Background(), sc, st.StateDir(), log)
		switch {
		case errors.Is(err, sources.ErrNotImplemented):
			log.Warn("source type not implemented yet, skipping", "id", sc.ID, "type", sc.Type)
			continue
		case errors.Is(err, gdrive.ErrNoToken):
			log.Warn("source not signed in, skipping; run: homebackupd -config <file> auth "+sc.ID, "id", sc.ID)
			continue
		case err != nil:
			return fmt.Errorf("source %s: %w", sc.ID, err)
		}
		eng.Register(src, sc.Type, time.Duration(sc.Schedule))
		eng.KeepCopies(sc.ID, sc.Options["copies"] == "keep")
	}

	// Paired devices authenticate with their own tokens. HOMEBACKUP_TOKEN is an
	// optional admin token for scripts and curl; it is tried first because
	// that needs no look into the catalog.
	tokens := api.Authenticators{}
	if t := os.Getenv("HOMEBACKUP_TOKEN"); t != "" {
		tokens = append(tokens, api.StaticTokens{t})
	}
	tokens = append(tokens, &api.DeviceTokens{Catalog: cat, Log: log})

	cert, err := loadCert(cfg, st.StateDir())
	if err != nil {
		return err
	}
	fingerprint := ""
	if cert != nil {
		fingerprint = tlsutil.Fingerprint(*cert)
	}

	thumbGen := thumbs.New(filepath.Join(st.StateDir(), "thumbs"), log)
	log.Info("thumbnails", "tools", thumbGen.Tools())

	// Photo search: descriptions and embeddings from a model server.
	var searchAPI *api.Search
	if sc := cfg.Search; sc != nil {
		idx, err := search.OpenIndex(filepath.Join(st.StateDir(), "search.db"))
		if err != nil {
			return fmt.Errorf("open search index: %w", err)
		}
		defer idx.Close()
		llm := &search.Client{Endpoint: sc.Endpoint, APIKey: sc.APIKey, VisionModel: sc.VisionModel, EmbedModel: sc.EmbedModel}
		workers := sc.Workers
		if workers == 0 {
			workers = 2
		}
		svc := &search.Service{Index: idx, LLM: llm, Log: log, Engine: eng}
		searchAPI = &api.Search{
			Service: svc,
			Indexer: &search.Indexer{Index: idx, LLM: llm, Thumbs: thumbGen, Engine: eng, Log: log, Workers: workers},
		}
		searchAPI.Indexer.Service = svc
		searchAPI.Indexer.NoPlaceGuesses = sc.GuessPlaces != nil && !*sc.GuessPlaces
		if sc.Faces != "" {
			searchAPI.Indexer.Faces = search.NewFaceClient(sc.Faces)
			log.Info("people", "faceService", sc.Faces)
		}
		log.Info("photo search", "endpoint", sc.Endpoint, "vision", sc.VisionModel, "embed", sc.EmbedModel)
	}
	if flag.Arg(0) == "place-check" {
		if searchAPI == nil || searchAPI.Indexer.NoPlaceGuesses {
			return errors.New(`guessing places is not set up: it needs a "search" section in the configuration file, without "guessPlaces": false`)
		}
		n := 100
		if v := flag.Arg(1); v != "" {
			if n, err = strconv.Atoi(v); err != nil || n < 1 {
				return errors.New("usage: homebackupd place-check [number of pictures]")
			}
		}
		return runPlaceCheck(context.Background(), searchAPI.Indexer, n)
	}
	if flag.Arg(0) == "search-check" {
		if searchAPI == nil {
			return errors.New(`photo search is not set up: add a "search" section to the configuration file`)
		}
		return runSearchCheck(context.Background(), searchAPI.Service, cat, flag.Arg(1))
	}
	if flag.Arg(0) == "index" {
		if searchAPI == nil {
			return errors.New(`photo search is not set up: add a "search" section to the configuration file`)
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return runIndex(ctx, searchAPI.Indexer, log)
	}

	// Shared albums: the key that signs PIN cookies is kept so that a
	// restart does not ask every viewer for the PIN again.
	shareKey, err := loadOrCreateKey(filepath.Join(st.StateDir(), "share.key"))
	if err != nil {
		return fmt.Errorf("share key: %w", err)
	}
	sharing := &api.Sharing{Key: shareKey}
	if sh := cfg.Sharing; sh != nil {
		sharing.PublicURL = sh.PublicURL
		if a := sh.Access; a != nil {
			sharing.Access = &cfaccess.Verifier{TeamDomain: a.TeamDomain, Audiences: a.Audiences}
			log.Info("shared albums can be limited by e-mail", "team", a.TeamDomain)
		}
	}

	started := time.Now().UTC()
	hostname, _ := os.Hostname()
	hostname = strings.TrimSuffix(hostname, ".local")
	sourceOptions := map[string]map[string]string{}
	for _, sc := range cfg.Sources {
		sourceOptions[sc.ID] = sc.Options
	}
	var mapTiles *api.MapTiles
	if cfg.Map != nil && cfg.Map.Tiles != "" {
		mapTiles = &api.MapTiles{URL: cfg.Map.Tiles, Attribution: cfg.Map.Attribution}
	}
	srv := &api.Server{
		MapTiles:        mapTiles,
		Version:         version,
		CertFingerprint: fingerprint,
		Tokens:          tokens,
		Log:             log,
		Logs:            recent,
		Engine:          eng,
		Thumbs:          thumbGen,
		Search:          searchAPI,
		Sharing:         sharing,
		UI:              web.Handler(version),
		Status: func() api.Status {
			s := api.Status{
				Version: version, Started: started, Hostname: hostname, Listen: cfg.Listen,
				TLS: cert != nil, Bonjour: cfg.BonjourEnabled(), Root: st.Root(),
				Retention: &api.Retention{
					TrashDays: cfg.Retention.TrashDays, VersionDays: cfg.Retention.VersionDays, MaxVersions: cfg.Retention.MaxVersions,
				},
			}
			if du, err := st.DiskUsage(); err == nil {
				s.Disk = &api.Disk{Total: du.Total, Free: du.Free, Used: du.Used()}
			}
			ctx := context.Background()
			if devs, err := cat.ListDevices(ctx); err == nil {
				s.Devices = len(devs)
			}
			totals, err := cat.SourceTotals(ctx)
			if err != nil {
				log.Error("status totals", "err", err)
			}
			infos, err := eng.Sources(ctx)
			if err != nil {
				log.Error("status", "err", err)
			}
			for _, in := range infos {
				ss := api.SourceStatus{
					ID: in.ID, Type: in.Type, Running: in.Running, LastSync: in.State.LastSync, LastErr: in.State.LastError,
					Options: sourceOptions[in.ID],
				}
				if in.Schedule > 0 {
					ss.Schedule = in.Schedule.String()
				}
				if t, ok := totals[in.ID]; ok {
					ss.Files, ss.Bytes, ss.TrashedFiles, ss.TrashedBytes = t.Files, t.Bytes, t.TrashedFiles, t.TrashedBytes
				}
				s.Sources = append(s.Sources, ss)
			}
			return s
		},
	}

	httpSrv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	if cert != nil {
		httpSrv.TLSConfig = &tls.Config{Certificates: []tls.Certificate{*cert}, MinVersion: tls.VersionTLS12}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	engDone := make(chan struct{})
	go func() {
		eng.Run(ctx)
		close(engDone)
	}()
	defer func() { <-engDone }()
	go warmThumbnails(ctx, eng, thumbGen, log)
	go srv.KeepWarm(ctx)
	if searchAPI != nil {
		go searchAPI.Indexer.Run(ctx)
	}

	if cfg.BonjourEnabled() {
		if _, portStr, err := net.SplitHostPort(cfg.Listen); err == nil {
			port, _ := strconv.Atoi(portStr)
			host, _ := os.Hostname()
			txt := []string{"v=1", "tls=" + strconv.FormatBool(cert != nil)}
			if fingerprint != "" {
				txt = append(txt, "fp="+fingerprint)
			}
			go discovery.Advertise(ctx, "homebackup on "+strings.TrimSuffix(host, ".local"), port, txt, log)
		}
	}

	errc := make(chan error, 1)
	go func() {
		scheme := "http"
		if cert != nil {
			scheme = "https"
		}
		log.Info("listening", "addr", cfg.Listen, "scheme", scheme, "root", cfg.Root, "version", version)
		log.Info("dashboard", "url", dashboardURL(cfg, cert != nil))
		if cert != nil {
			log.Info("server key", "fingerprint", tlsutil.ShortFingerprint(fingerprint))
			errc <- httpSrv.ListenAndServeTLS("", "")
		} else {
			errc <- httpSrv.ListenAndServe()
		}
	}()

	select {
	case err := <-errc:
		stop() // stop the engine too
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
		log.Info("shutting down")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return httpSrv.Shutdown(shutdownCtx)
	}
	return nil
}

// runIndex describes every photo and video that has no description yet,
// then exits. The server does the same in the background; this is for
// filling the index before search is turned on in the server's own
// configuration, and it is safe to run while the server is up.
func runIndex(ctx context.Context, ix *search.Indexer, log *slog.Logger) error {
	for {
		n, err := ix.Pass(ctx)
		switch {
		case ctx.Err() != nil:
			return nil
		case errors.Is(err, search.ErrUnavailable):
			log.Warn("model server unavailable, retrying in a minute", "err", err)
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(time.Minute):
			}
		case err != nil:
			return err
		case n == 0:
			if _, err := ix.Categorize(ctx); err != nil && ctx.Err() == nil {
				log.Warn("cannot sort tags into categories; the server retries when it runs", "err", err)
			}
			if _, err := ix.Reembed(ctx); err != nil && ctx.Err() == nil {
				log.Warn("cannot refresh embeddings; the server retries when it runs", "err", err)
			}
			if _, err := ix.JudgePairs(ctx); err != nil && ctx.Err() == nil {
				log.Warn("cannot compare similar pictures; the server retries when it runs", "err", err)
			}
			log.Info("photo index is up to date")
			return nil
		}
	}
}

// loadOrCreateKey reads a 32-byte secret, creating it on first use.
func loadOrCreateKey(path string) ([]byte, error) {
	if b, err := os.ReadFile(path); err == nil && len(b) == 32 {
		return b, nil
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	return b, os.WriteFile(path, b, 0o600)
}

// dashboardURL is the address to open in a browser on the home network.
func dashboardURL(cfg config.Config, tls bool) string {
	scheme := "http"
	if tls {
		scheme = "https"
	}
	host, port, err := net.SplitHostPort(cfg.Listen)
	if err != nil {
		return scheme + "://" + cfg.Listen + "/"
	}
	switch host {
	case "", "0.0.0.0", "::":
		h, _ := os.Hostname()
		host = strings.TrimSuffix(h, ".local") + ".local"
	}
	return fmt.Sprintf("%s://%s/", scheme, net.JoinHostPort(host, port))
}

// runAuth signs a source in to its cloud account and saves the token.
func runAuth(cfg config.Config, stateDir, id string) error {
	for _, sc := range cfg.Sources {
		if sc.ID != id {
			continue
		}
		if sc.Type != "gdrive" {
			return fmt.Errorf("source %s (%s) does not need sign-in", id, sc.Type)
		}
		creds, tokenFile, err := sources.GDriveFiles(sc, stateDir)
		if err != nil {
			return err
		}
		oc, err := gdrive.LoadOAuthConfig(creds)
		if err != nil {
			return err
		}
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
		defer cancel()
		ctx, cancelTimeout := context.WithTimeout(ctx, 10*time.Minute)
		defer cancelTimeout()
		err = gdrive.Authorize(ctx, oc, tokenFile, func(u string) {
			fmt.Println("Open this link in a browser on this computer and sign in to Google:")
			fmt.Println()
			fmt.Println("  " + u)
			fmt.Println()
			openBrowser(u)
		})
		if err != nil {
			return err
		}
		fmt.Println("Signed in. Token saved to", tokenFile)
		return nil
	}
	return fmt.Errorf("no source with id %q in config", id)
}

// openBrowser tries to open u in the default browser; failures are ignored
// because the link is also printed.
func openBrowser(u string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", u)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", u)
	default:
		cmd = exec.Command("xdg-open", u)
	}
	_ = cmd.Start()
}

// loadCert returns the TLS certificate to serve, or nil for plain HTTP.
func loadCert(cfg config.Config, stateDir string) (*tls.Certificate, error) {
	var (
		cert tls.Certificate
		err  error
	)
	switch cfg.TLSMode() {
	case "off":
		return nil, nil
	case "files":
		cert, err = tlsutil.Load(cfg.TLS.CertFile, cfg.TLS.KeyFile)
	default:
		cert, err = tlsutil.LoadOrCreateSelfSigned(filepath.Join(stateDir, "tls"), time.Now())
	}
	if err != nil {
		return nil, fmt.Errorf("tls certificate: %w", err)
	}
	return &cert, nil
}
