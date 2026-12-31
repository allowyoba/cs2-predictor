package main

import (
	"context"
	"log/slog"
	"net/http"
	"os/signal"
	"syscall"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"cybersport-predictor/internal/app/httpapi"
	"cybersport-predictor/internal/platform/matchcard"
)

func serveMedia() error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if _, err := matchcard.DefaultRenderer.Render(ctx, matchcard.Scene{Kind: "match", First: "A", Second: "B"}, false); err != nil {
		return err
	}
	registry := prometheus.NewRegistry()
	renders := prometheus.NewCounterVec(prometheus.CounterOpts{Name: "media_render_requests_total", Help: "Render requests by HTTP status."}, []string{"code"})
	registry.MustRegister(renders)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz/ready", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"UP"}`))
	})
	mux.Handle("/", httpapi.NewRouter(httpapi.RouterDeps{InternalOnly: true, Registry: registry, Version: version, Commit: commit, BuildTime: buildTime}))
	mux.Handle(matchcard.RenderPath, promhttp.InstrumentHandlerCounter(renders, matchcard.RenderHandler(commit)))
	return serveRole(ctx, roleMedia, "8080", mux, slog.Default(), func() {})
}
