package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/Untitled572/pixiv-curator/internal/accounts"
	"github.com/Untitled572/pixiv-curator/internal/admin"
	"github.com/Untitled572/pixiv-curator/internal/app"
	"github.com/Untitled572/pixiv-curator/internal/jobs"
	"github.com/Untitled572/pixiv-curator/internal/media"
	"github.com/Untitled572/pixiv-curator/internal/network"
	"github.com/Untitled572/pixiv-curator/internal/pixiv"
	"github.com/Untitled572/pixiv-curator/internal/secret"
	"github.com/Untitled572/pixiv-curator/internal/store/sqlite"

	"github.com/Untitled572/pixiv-curator/internal/config"
	"github.com/Untitled572/pixiv-curator/internal/httpapi"
)

// version can be overridden using go build -ldflags "-X main.version=...".
var version = "dev"

func main() {
	if err := start(); err != nil {
		slog.Error("server stopped", "error", err)
		os.Exit(1)
	}
}

func start() error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("load configuration: %w", err)
	}

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: cfg.LogLevel,
	}))
	slog.SetDefault(logger)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return run(ctx, logger, cfg)
}

func run(ctx context.Context, logger *slog.Logger, cfg config.Config) error {
	store, err := sqlite.Open(ctx, cfg.DatabasePath)
	if err != nil {
		return fmt.Errorf("open catalog: %w", err)
	}
	defer store.Close()
	var token string
	if cfg.AdminTokenFile != "" {
		token, err = secret.Read(cfg.AdminTokenFile)
		if err != nil {
			return fmt.Errorf("read admin credential: %w", err)
		}
	}
	var oauth pixiv.OAuthConfig
	if cfg.OAuthConfigFile != "" {
		oauth, err = pixiv.ReadOAuthConfig(cfg.OAuthConfigFile)
		if err != nil {
			return fmt.Errorf("read OAuth configuration: %w", err)
		}
	}
	auth := httpapi.NewAuth([]byte(token), httpapi.AuthOptions{PublicOrigin: cfg.PublicBaseURL, RememberedSessions: store, SecureCookies: len(cfg.PublicBaseURL) >= 8 && cfg.PublicBaseURL[:8] == "https://"})
	service := app.NewCatalog(store)
	images := app.NewImages(store, cfg.PublicBaseURL)
	if err = store.CleanupSelectionHistory(ctx); err != nil {
		return fmt.Errorf("clean selection history: %w", err)
	}
	networkSettings, err := network.Open(cfg.NetworkConfigFile)
	if err != nil {
		return fmt.Errorf("load network settings: %w", err)
	}
	apiTransport := http.DefaultTransport.(*http.Transport).Clone()
	apiTransport.Proxy = networkSettings.Proxy
	defer apiTransport.CloseIdleConnections()
	previewProxy := media.NewProxyWithResolver(networkSettings.Proxy)
	if err := previewProxy.EnablePreviewCache(filepath.Join(filepath.Dir(cfg.DatabasePath), "preview-cache")); err != nil {
		slog.Warn("preview cache disabled", "error", err)
	}
	store.SetPreviewPurgeHook(previewProxy.PurgePreviewURLs)
	livePreviewURLs, err := store.LivePreviewURLs(ctx)
	if err != nil {
		return fmt.Errorf("read preview references: %w", err)
	}
	if err := previewProxy.PrunePreviewURLs(livePreviewURLs); err != nil {
		slog.Warn("preview cache prune failed", "error", err)
	}
	defer previewProxy.CloseIdleConnections()
	client, err := accounts.Open(ctx, store, filepath.Join(filepath.Dir(cfg.DatabasePath), "private", "accounts"), cfg.PixivTokenFile, oauth, apiTransport)
	if err != nil {
		return fmt.Errorf("load accounts: %w", err)
	}
	workerCtx, stopWorker := context.WithCancel(ctx)
	snapshotDone := store.StartSelectionSnapshots(workerCtx)
	observationDone := images.StartImageObservations(workerCtx)
	collectionDone := make(chan struct{})
	discoveryDone := make(chan struct{})
	maintenanceDone := make(chan struct{})
	go func() {
		defer close(maintenanceDone)
		app.RunMaintenance(workerCtx, store, func(error) { logger.Warn("local maintenance failed") })
	}()
	ingestion := app.NewIngest(store, client)
	recommender := app.NewRecommender(store, client)
	if err := recommender.PrepareRefill(workerCtx); err != nil {
		logger.Warn("recommendation refill bootstrap failed")
	}
	handlers := ingestion.Handlers()
	handlers["follow_artist"] = app.NewRemoteFollows(store, client).Handler
	handlers["bookmark_artwork"] = app.NewRemoteBookmarks(store, client).Handler
	collection := jobs.NewWorker(store.JobLane(false), handlers)
	discovery := jobs.NewWorker(store.JobLane(true), map[string]jobs.Handler{
		"recommend_artists":     recommender.Handler,
		"recommendation_refill": recommender.Refill,
	})
	go func() { defer close(collectionDone); _ = collection.Run(workerCtx) }()
	go func() { defer close(discoveryDone); _ = discovery.Run(workerCtx) }()
	defer func() {
		stopWorker()
		<-collectionDone
		<-discoveryDone
		<-maintenanceDone
		<-observationDone
		<-snapshotDone
	}()
	listener, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}

	server := &http.Server{
		Handler: httpapi.NewHandlerWithRoutes(version, func(mux *http.ServeMux) {
			auth.Register(mux)
			mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Cache-Control", "no-store")
				http.Redirect(w, r, "/admin/", http.StatusFound)
			})
			httpapi.RegisterAccounts(mux, client, auth)
			httpapi.RegisterAccountOptions(mux, client, auth)
			httpapi.RegisterHistory(mux, store, auth)
			httpapi.RegisterLibrary(mux, store, auth)
			httpapi.RegisterLibraryCleanup(mux, store, auth)
			httpapi.RegisterImageFeedback(mux, store, auth)
			httpapi.RegisterNetwork(mux, networkSettings, auth)
			httpapi.RegisterCollectionSchedule(mux, store, auth)
			mux.HandleFunc("GET /admin/login", admin.Login)
			mux.Handle("GET /admin/{$}", auth.BrowserMiddleware(http.HandlerFunc(admin.Home)))
			httpapi.RegisterImages(mux, images, previewProxy, auth)
			httpapi.RegisterRecommendations(mux, recommender, auth)
			mux.Handle("/admin/", auth.Middleware(httpapi.NewAdminHandler(service)))
			mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
				checkCtx, cancel := context.WithTimeout(r.Context(), time.Second)
				defer cancel()
				ready := store.Ping(checkCtx) == nil
				select {
				case <-collectionDone:
					ready = false
				case <-discoveryDone:
					ready = false
				default:
				}
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Cache-Control", "no-store")
				if !ready {
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = w.Write([]byte(`{"error":{"code":"NOT_READY"}}`))
					return
				}
				_, _ = w.Write([]byte(`{"status":"ready"}`))
			})
		}),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
	defer server.Close()

	serveErr := make(chan error, 1)
	go func() {
		serveErr <- server.Serve(listener)
	}()
	logger.Info("server started", "addr", listener.Addr().String(), "version", version)

	select {
	case err := <-serveErr:
		return checkServeError(err)
	case <-ctx.Done():
		logger.Info("shutting down")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}
	return checkServeError(<-serveErr)
}

func checkServeError(err error) error {
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve: %w", err)
	}
	return nil
}
