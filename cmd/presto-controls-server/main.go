// presto-controls-server is the server for phones with lights and music screens:
// approving phones, their status, settings and system updates, and the lights.
//
//	presto-controls-server serve  [-config /srv/presto-controls/data/config.json]
//	presto-controls-server admin  -config ... <command> [args]
//
// The admin commands talk to the running server over a Unix socket that only
// root and the server's group can open.
package main

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"presto-controls-server/internal/alerts"
	"presto-controls-server/internal/api"
	"presto-controls-server/internal/hub"
	"presto-controls-server/internal/lights"
	"presto-controls-server/internal/ops"
	"presto-controls-server/internal/store"
	"presto-controls-server/internal/web"
	"presto-shared/pki"
)

// Config is the server's JSON configuration.
type Config struct {
	Listen       string `json:"listen"`         // default ":443"
	ServerCert   string `json:"server_cert"`    // chain PEM
	ServerKey    string `json:"server_key"`     // key PEM
	EnrollCACert string `json:"enroll_ca_cert"` // enrollment CA PEM
	EnrollCAKey  string `json:"enroll_ca_key"`
	Database     string `json:"database"`
	UpdatesDir   string `json:"updates_dir"` // packages for the phones
	FloorGB      int64  `json:"floor_gb"`    // keep this much free
	AdminSocket  string `json:"admin_socket"`
	LogLevel     string `json:"log_level"`
	// HomeAssistantDNS ("host:port") looks up Home Assistant's name, if the
	// system's resolver doesn't know it.
	HomeAssistantDNS string `json:"home_assistant_dns"`
	// SpotifyClientID is this installation's own Spotify app; empty: no Spotify.
	SpotifyClientID string `json:"spotify_client_id"`

	Alerts alerts.Config `json:"alerts"`
}

func loadConfig(path string) (Config, error) {
	c := Config{
		Listen:      ":443",
		Database:    "/srv/presto-controls/data/controls.db",
		UpdatesDir:  "/srv/presto-controls/data/updates",
		FloorGB:     20,
		AdminSocket: "/run/presto-controls/admin.sock",
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return c, err
	}
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return c, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: presto-controls-server serve|admin -config FILE ...")
		os.Exit(2)
	}
	fs := flag.NewFlagSet(os.Args[1], flag.ExitOnError)
	cfgPath := fs.String("config", "/srv/presto-controls/data/config.json", "config file")
	_ = fs.Parse(os.Args[2:])
	cfg, err := loadConfig(*cfgPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	switch os.Args[1] {
	case "serve":
		err = serve(cfg)
	case "admin":
		err = adminClient(cfg.AdminSocket, fs.Args())
	default:
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func serve(cfg Config) error {
	level := slog.LevelInfo
	if cfg.LogLevel == "debug" {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: level}))

	st, err := store.Open(cfg.Database)
	if err != nil {
		return err
	}
	defer st.Close()
	caCerts, err := pki.LoadCerts(cfg.EnrollCACert)
	if err != nil {
		return err
	}
	caKey, err := pki.LoadKey(cfg.EnrollCAKey)
	if err != nil {
		return err
	}
	tlsCert, err := tlsKeyPair(cfg.ServerCert, cfg.ServerKey)
	if err != nil {
		return err
	}

	srv := &api.Server{
		Store: st, Hub: hub.New(st, log), EnrollCA: caCerts[0], EnrollCAKey: caKey,
		UpdatesDir: cfg.UpdatesDir, FloorBytes: cfg.FloorGB << 30, Log: log,
		Lights: &lights.Service{Store: st, HTTP: lights.NewHTTPClient(cfg.HomeAssistantDNS)},
	}
	httpSrv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           routes(srv, log, cfg.SpotifyClientID),
		TLSConfig:         srv.TLSConfig(tlsCert),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	channels, err := cfg.Alerts.Channels()
	if err != nil {
		return err
	}
	eng := &alerts.Engine{Store: st, Online: srv.Hub.Online, Channels: channels,
		Thresholds: cfg.Alerts.Thresholds(), Log: log}
	if leaf, err := x509.ParseCertificate(tlsCert.Certificate[0]); err == nil {
		eng.ServerCertExpiry = leaf.NotAfter
	}
	go eng.Run(ctx, 30*time.Second)
	go srv.Lights.Watch(ctx, srv.Hub, log)

	adm, err := startAdmin(ctx, cfg.AdminSocket, srv, eng, log)
	if err != nil {
		return err
	}
	defer adm.Close()
	go monitorStorage(ctx, srv, log)

	errc := make(chan error, 1)
	go func() {
		log.Info("listening", "addr", cfg.Listen)
		errc <- httpSrv.ListenAndServeTLS("", "")
	}()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return httpSrv.Shutdown(sctx)
}

// routes sends the API's paths to the API and everything else to the admin
// page, which has its own login.
func routes(srv *api.Server, log *slog.Logger, spotifyClientID string) http.Handler {
	mux, o := http.NewServeMux(), ops.Ops{Srv: srv}
	srv.Favorites = o.PhoneFavorite
	mux.Handle("/v1/", srv.Handler())
	mux.Handle("/", (&web.Server{Ops: o, Log: log, SpotifyClientID: spotifyClientID}).Handler())
	return mux
}

// monitorStorage raises storage warnings at 70/80/90/95 %, each
// threshold once per crossing.
func monitorStorage(ctx context.Context, srv *api.Server, log *slog.Logger) {
	thresholds := []float64{70, 80, 90, 95}
	last := 0.0
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		info, err := srv.StorageInfo()
		if err == nil {
			level := 0.0
			for _, th := range thresholds {
				if info.UsedPct >= th {
					level = th
				}
			}
			if level > last {
				sev := "warning"
				if level >= 90 {
					sev = "critical"
				}
				log.Warn("server storage", "used_pct", info.UsedPct, "threshold", level)
				_ = srv.Store.AddEvent(ctx, "server", "server_storage", sev,
					fmt.Sprintf(`{"used_pct":%.1f,"threshold":%.0f}`, info.UsedPct, level))
			}
			last = level
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
