package daemon

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/KilianSen/used/internal/config"
)

func TestSystemDaemonRefusesShutdown(t *testing.T) {
	cfg, _ := config.Default("")
	cfg.System = true
	d := &Daemon{cfg: cfg, log: slog.New(slog.DiscardHandler)}
	w := httptest.NewRecorder()
	d.routes().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/shutdown", nil))
	if w.Code != http.StatusForbidden {
		t.Fatalf("got %d, want 403", w.Code)
	}
}
