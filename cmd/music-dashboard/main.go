package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path"
	"sync"
	"time"

	musicdashboard "music-dashboard"
	"music-dashboard/internal/audio"
	"music-dashboard/internal/bluetooth"
	"music-dashboard/internal/config"
	"music-dashboard/internal/local"
	"music-dashboard/internal/mcp"
	"music-dashboard/internal/platform"
	"music-dashboard/internal/radio"
	"music-dashboard/internal/services"
	"music-dashboard/internal/system"
	"music-dashboard/internal/updates"
	"music-dashboard/internal/youtube"
)

type appContainer struct {
	handler  http.Handler
	audioEng *audio.Engine
	mcpMgr   *mcp.Manager
}

func resolveStaticFS(staticDir string, embedded fs.FS) fs.FS {
	if staticDir != "" {
		if info, err := os.Stat(staticDir); err == nil && info.IsDir() {
			return os.DirFS(staticDir)
		}
	}
	if embedded != nil {
		if sub, err := fs.Sub(embedded, "static"); err == nil {
			return sub
		}
	}
	return nil
}

func serveFSFile(w http.ResponseWriter, fsys fs.FS, name, contentType string, extraHeaders map[string]string) bool {
	if fsys == nil {
		return false
	}
	cleanName := path.Clean(name)
	data, err := fs.ReadFile(fsys, cleanName)
	if err != nil {
		return false
	}
	for k, v := range extraHeaders {
		w.Header().Set(k, v)
	}
	if contentType != "" {
		w.Header().Set("Content-Type", contentType)
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
	return true
}

func buildApp(cfg config.Config, logger *slog.Logger, embedded fs.FS) appContainer {
	mux := http.NewServeMux()
	activeFS := resolveStaticFS(cfg.StaticDir, embedded)

	runner := platform.NewExecRunner()
	authMgr := platform.NewAuthManager(cfg.ConfigDir)

	audioEng := audio.NewEngine(cfg, runner, logger)
	radioMgr := radio.NewManager(cfg, runner, logger)
	ytMgr := youtube.NewManager(cfg, runner, logger)
	localMgr := local.NewManager(cfg, runner, logger)

	audioEng.SetPlayers(ytMgr, radioMgr, localMgr)
	radioMgr.SetAudioCoordinator(audioEng)
	ytMgr.SetAudioCoordinator(audioEng)
	localMgr.SetAudioCoordinator(audioEng)

	sysMgr := system.NewManager(cfg, authMgr, runner, nil, musicdashboard.ThirdPartyLicenses, logger)
	svcMgr := services.NewManager(cfg, authMgr, runner, audioEng)
	updMgr := updates.NewManager(cfg, authMgr, runner, logger)
	btMgr := bluetooth.NewManager(cfg, runner, logger)
	mcpMgr := mcp.NewManager(cfg, authMgr, mcp.Deps{
		Audio:     audioEng,
		YouTube:   ytMgr,
		Radio:     radioMgr,
		Local:     localMgr,
		Bluetooth: btMgr,
		Services:  svcMgr,
		System:    sysMgr,
	}, logger)
	sysMgr.SetMCPProvider(mcpMgr)

	audioEng.RegisterRoutes(mux)
	radioMgr.RegisterRoutes(mux)
	ytMgr.RegisterRoutes(mux)
	localMgr.RegisterRoutes(mux)
	sysMgr.RegisterRoutes(mux)
	svcMgr.RegisterRoutes(mux)
	updMgr.RegisterRoutes(mux)
	btMgr.RegisterRoutes(mux)
	mcpMgr.RegisterRoutes(mux)

	if activeFS != nil {
		mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(activeFS)))
	}

	noCacheHeaders := map[string]string{
		"Cache-Control": "no-cache, no-store, must-revalidate",
		"Pragma":        "no-cache",
		"Expires":       "0",
	}

	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		if serveFSFile(w, activeFS, "index.html", "text/html; charset=utf-8", noCacheHeaders) {
			return
		}
		platform.WriteJSON(w, http.StatusOK, map[string]string{
			"message": "Pi Music Server Dashboard API is running.",
		})
	})

	mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		if serveFSFile(w, activeFS, "favicon.ico", "image/x-icon", nil) {
			return
		}
		if activeFS != nil {
			if _, err := fs.Stat(activeFS, "favicon.svg"); err == nil {
				if pngBytes, ok := sysMgr.CustomIconPNG(); ok {
					w.Header().Set("Content-Type", "image/png")
					w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
					w.Header().Set("Pragma", "no-cache")
					w.Header().Set("Expires", "0")
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write(pngBytes)
					return
				}
				if sysMgr.CurrentAppIcon() != system.DefaultAppIcon {
					svg := sysMgr.FaviconSVG("")
					w.Header().Set("Content-Type", "image/svg+xml")
					w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
					w.Header().Set("Pragma", "no-cache")
					w.Header().Set("Expires", "0")
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte(svg))
					return
				}
				if serveFSFile(w, activeFS, "favicon.svg", "image/svg+xml", noCacheHeaders) {
					return
				}
			}
		}
		w.WriteHeader(http.StatusNoContent)
	})

	return appContainer{
		handler:  platform.Recover(logger)(mux),
		audioEng: audioEng,
		mcpMgr:   mcpMgr,
	}
}

func buildHandler(cfg config.Config, logger *slog.Logger, embedded fs.FS) http.Handler {
	return buildApp(cfg, logger, embedded).handler
}

func run(ctx context.Context, cfg config.Config, logger *slog.Logger) error {
	app := buildApp(cfg, logger, musicdashboard.StaticFS)

	if app.mcpMgr.IsEnabled() {
		if _, err := app.mcpMgr.StartDedicatedServer(ctx, 0); err != nil {
			logger.Warn("failed to start dedicated MCP HTTP server", "error", err)
		}
	}

	var bgWG sync.WaitGroup
	if !cfg.MockMode {
		bgWG.Add(2)
		go func() {
			defer bgWG.Done()
			app.audioEng.LineInAutoPauseLoop(ctx)
		}()
		go func() {
			defer bgWG.Done()
			app.audioEng.AutoSwitchWatcherLoop(ctx)
		}()
	}

	addr := fmt.Sprintf("%s:%d", cfg.Host, cfg.Port)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		app.mcpMgr.StopDedicatedServer(context.Background())
		bgWG.Wait()
		return err
	}

	srv := &http.Server{
		Addr:              addr,
		Handler:           app.handler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("music-dashboard server starting",
			"addr", addr,
			"version", config.AppVersion,
			"mode", cfg.Mode,
			"mock", cfg.MockMode,
		)
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	select {
	case err := <-errCh:
		app.mcpMgr.StopDedicatedServer(context.Background())
		bgWG.Wait()
		return err
	case <-ctx.Done():
		logger.Info("shutdown signal received, stopping server")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err := srv.Shutdown(shutdownCtx)
		app.mcpMgr.StopDedicatedServer(shutdownCtx)
		if err != nil {
			bgWG.Wait()
			return err
		}
		serveErr := <-errCh
		bgWG.Wait()
		return serveErr
	}
}

func main() {
	host := flag.String("host", "0.0.0.0", "HTTP listen host")
	port := flag.Int("port", 8000, "HTTP listen port")
	staticDir := flag.String("static-dir", "", "Path to external static directory (falls back to embedded static assets)")
	configDir := flag.String("config-dir", "", "Path to config directory (default: ~/.config/music-dashboard)")
	dataDir := flag.String("data-dir", "", "Path to data directory (default: ./data)")
	mockFlag := flag.Bool("mock", false, "Enable mock mode without Linux audio/system binaries")
	flag.Parse()

	portExplicit := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "port" {
			portExplicit = true
		}
	})
	selectedPort := 0
	if portExplicit {
		selectedPort = *port
	}

	cfg := config.Load(config.LoadOptions{
		Host:      *host,
		Port:      selectedPort,
		StaticDir: *staticDir,
		ConfigDir: *configDir,
		DataDir:   *dataDir,
		MockFlag:  *mockFlag,
	})
	logger := config.SetupLogger(cfg.LogLevel)
	slog.SetDefault(logger)

	ctx, stop := signal.NotifyContext(context.Background(), shutdownSignals()...)
	defer stop()

	if err := run(ctx, cfg, logger); err != nil {
		logger.Error("server exited with error", "error", err)
		os.Exit(1)
	}
}
