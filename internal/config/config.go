// Package config loads the homebackupd configuration file.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"
	"time"
)

// Duration is a time.Duration that unmarshals from strings like "1h" or "30m".
type Duration time.Duration

// UnmarshalJSON implements json.Unmarshaler.
func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return fmt.Errorf("duration must be a string like \"1h\": %w", err)
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return err
	}
	*d = Duration(v)
	return nil
}

// Retention controls how long deleted files and old versions are kept.
type Retention struct {
	TrashDays   int `json:"trashDays"`
	VersionDays int `json:"versionDays"`
	MaxVersions int `json:"maxVersions"`
}

// Source configures one backup source.
type Source struct {
	ID       string            `json:"id"`
	Type     string            `json:"type"`
	Schedule Duration          `json:"schedule"`
	Options  map[string]string `json:"options,omitempty"`
}

// Config is the top-level configuration.
type Config struct {
	Listen    string    `json:"listen"`
	Root      string    `json:"root"`
	TLS       TLS       `json:"tls"`
	Bonjour   *bool     `json:"bonjour,omitempty"`
	Retention Retention `json:"retention"`
	Sources   []Source  `json:"sources"`
	// Search turns on photo search by description. Optional.
	Search *Search `json:"search,omitempty"`
	// Sharing configures links to shared albums. Optional.
	Sharing *Sharing `json:"sharing,omitempty"`
	// Map configures the map of where pictures were taken. Optional.
	Map *Map `json:"map,omitempty"`
}

// Map configures the map page. Without it the page draws country outlines
// and town names that are built into the server, and nothing is asked of
// any other computer.
type Map struct {
	// Tiles is the address template of a map tile server, such as
	// "https://tile.openstreetmap.org/{z}/{x}/{y}.png". With it the map has
	// streets and terrain, and the tile server sees which parts of the
	// world the browser looks at.
	Tiles string `json:"tiles,omitempty"`
	// Attribution is the credit the tile server asks to be shown.
	Attribution string `json:"attribution,omitempty"`
}

// Sharing configures shared albums: read-only links to a set of photos.
// They work without any of this on the home network; these settings are
// for reaching the server from outside.
type Sharing struct {
	// PublicURL is the address of the server from the internet, e.g.
	// "https://photos.example.com". Share links are built from it.
	PublicURL string `json:"publicURL,omitempty"`
	// Access describes the Cloudflare Access applications in front of
	// PublicURL. With it a share can be limited to e-mail addresses.
	Access *Access `json:"access,omitempty"`
}

// Access identifies Cloudflare Access applications.
type Access struct {
	// TeamDomain is the team's login host, e.g. "example.cloudflareaccess.com".
	TeamDomain string `json:"teamDomain"`
	// Audiences are the AUD tags of the applications that cover this server.
	Audiences []string `json:"audiences"`
}

// Search configures photo search: a vision model describes each photo and
// video, and an embedding model makes the descriptions searchable in plain
// language. Both are reached through an OpenAI-compatible API (LM Studio,
// Ollama, llama.cpp, vLLM), normally on a computer in the home network, so
// photos do not leave it.
type Search struct {
	// Endpoint is the API base URL, e.g. "http://192.168.1.20:1234/v1".
	Endpoint string `json:"endpoint"`
	APIKey   string `json:"apiKey,omitempty"`
	// VisionModel describes images; EmbedModel embeds text.
	VisionModel string `json:"visionModel"`
	EmbedModel  string `json:"embedModel"`
	// Workers is how many photos are described at once (default 2).
	Workers int `json:"workers,omitempty"`
	// GuessPlaces lets the vision model say where a picture was taken when
	// the file does not record it (default true). Its answers are shown
	// as guesses.
	GuessPlaces *bool `json:"guessPlaces,omitempty"`
	// Faces is the address of the face service (tools/faces), such as
	// "http://127.0.0.1:8421". With it the faces in the pictures are
	// grouped into people. Optional.
	Faces string `json:"faces,omitempty"`
	// Pictures is the address of the picture model service
	// (tools/pictures), such as "http://127.0.0.1:8423". With it pictures
	// are also found by how they look, not only by their captions. Optional.
	Pictures string `json:"pictures,omitempty"`
}

// TLS configures HTTPS.
type TLS struct {
	// Mode is "auto" (default: HTTPS with a self-signed certificate unless
	// listening only on loopback), "self-signed", "files", or "off".
	Mode     string `json:"mode,omitempty"`
	CertFile string `json:"certFile,omitempty"`
	KeyFile  string `json:"keyFile,omitempty"`
}

// LoopbackOnly reports whether Listen accepts connections only from this machine.
func (c Config) LoopbackOnly() bool {
	host, _, err := net.SplitHostPort(c.Listen)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// TLSMode resolves "auto" to "self-signed" or "off".
func (c Config) TLSMode() string {
	switch c.TLS.Mode {
	case "", "auto":
		if c.LoopbackOnly() {
			return "off"
		}
		return "self-signed"
	}
	return c.TLS.Mode
}

// BonjourEnabled reports whether to advertise on the local network
// (default: on unless listening only on loopback).
func (c Config) BonjourEnabled() bool {
	if c.Bonjour != nil {
		return *c.Bonjour
	}
	return !c.LoopbackOnly()
}

// KnownSourceTypes lists the source types the server understands.
var KnownSourceTypes = map[string]bool{
	"gdrive":          true,
	"gphotos-takeout": true,
	"device-upload":   true,
	"drive":           true,
	"icloud-local":    true,
}

// Default returns a configuration with default values filled in.
func Default() Config {
	return Config{
		Listen: ":8420",
		Retention: Retention{
			TrashDays:   30,
			VersionDays: 30,
			MaxVersions: 100,
		},
	}
}

// Load reads and validates a configuration file.
func Load(path string) (Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return Config{}, err
	}
	defer f.Close()

	cfg := Default()
	dec := json.NewDecoder(f)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return Config{}, fmt.Errorf("parse %s: %w", path, err)
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, fmt.Errorf("invalid %s: %w", path, err)
	}
	return cfg, nil
}

// Validate checks the configuration for errors.
func (c Config) Validate() error {
	var errs []error
	if c.Root == "" {
		errs = append(errs, errors.New("root is required"))
	}
	switch c.TLS.Mode {
	case "", "auto", "self-signed", "off":
	case "files":
		if c.TLS.CertFile == "" || c.TLS.KeyFile == "" {
			errs = append(errs, errors.New("tls mode \"files\" needs certFile and keyFile"))
		}
	default:
		errs = append(errs, fmt.Errorf("unknown tls mode %q", c.TLS.Mode))
	}
	if _, _, err := net.SplitHostPort(c.Listen); err != nil {
		errs = append(errs, fmt.Errorf("listen: %w", err))
	}
	if c.Retention.TrashDays < 0 || c.Retention.VersionDays < 0 || c.Retention.MaxVersions < 0 {
		errs = append(errs, errors.New("retention values must not be negative"))
	}
	if s := c.Search; s != nil {
		if u, err := url.Parse(s.Endpoint); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			errs = append(errs, errors.New("search.endpoint must be an http(s) URL such as http://192.168.1.20:1234/v1"))
		}
		if s.VisionModel == "" || s.EmbedModel == "" {
			errs = append(errs, errors.New("search needs visionModel and embedModel"))
		}
		if s.Faces != "" {
			if u, err := url.Parse(s.Faces); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				errs = append(errs, errors.New("search.faces must be an http(s) URL such as http://127.0.0.1:8421"))
			}
		}
		if s.Pictures != "" {
			if u, err := url.Parse(s.Pictures); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				errs = append(errs, errors.New("search.pictures must be an http(s) URL such as http://127.0.0.1:8423"))
			}
		}
		if s.Workers < 0 || s.Workers > 16 {
			errs = append(errs, errors.New("search.workers must be between 1 and 16"))
		}
	}
	if sh := c.Sharing; sh != nil {
		if sh.PublicURL != "" {
			if u, err := url.Parse(sh.PublicURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				errs = append(errs, errors.New("sharing.publicURL must be an http(s) URL such as https://photos.example.com"))
			}
		}
		if a := sh.Access; a != nil && (a.TeamDomain == "" || strings.Contains(a.TeamDomain, "/") || len(a.Audiences) == 0) {
			errs = append(errs, errors.New("sharing.access needs teamDomain (like example.cloudflareaccess.com) and at least one audience"))
		}
	}
	if m := c.Map; m != nil && m.Tiles != "" {
		u, err := url.Parse(m.Tiles)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
			!strings.Contains(m.Tiles, "{z}") || !strings.Contains(m.Tiles, "{x}") || !strings.Contains(m.Tiles, "{y}") {
			errs = append(errs, errors.New("map.tiles must be an http(s) address with {z}, {x}, and {y} in it"))
		}
	}
	seen := map[string]bool{}
	for i, s := range c.Sources {
		if s.ID == "" {
			errs = append(errs, fmt.Errorf("sources[%d]: id is required", i))
		} else if seen[s.ID] {
			errs = append(errs, fmt.Errorf("sources[%d]: duplicate id %q", i, s.ID))
		}
		seen[s.ID] = true
		if !KnownSourceTypes[s.Type] {
			errs = append(errs, fmt.Errorf("sources[%d]: unknown type %q", i, s.Type))
		}
	}
	return errors.Join(errs...)
}
