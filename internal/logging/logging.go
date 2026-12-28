// Package logging builds the process-wide structured logger (slog, JSON by
// default) from configuration.
package logging

import (
	"io"
	"log/slog"
	"os"

	"github.com/strazahq/straza/internal/config"
)

// New returns a logger configured per cfg, writing to w. On Kubernetes every
// line names its pod in the attribute pod.
func New(cfg config.Log, w io.Writer) *slog.Logger {
	opts := &slog.HandlerOptions{Level: parseLevel(cfg.Level)}
	var h slog.Handler
	if cfg.Format == "text" {
		h = slog.NewTextHandler(w, opts)
	} else {
		h = slog.NewJSONHandler(w, opts)
	}
	log := slog.New(h)
	// The lines of several pods stand side by side in one log store, and a
	// pod's host name is its name.
	if os.Getenv("KUBERNETES_SERVICE_HOST") != "" {
		if host, err := os.Hostname(); err == nil {
			log = log.With("pod", host)
		}
	}
	return log
}

func parseLevel(s string) slog.Level {
	switch s {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}
