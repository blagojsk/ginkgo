package api_test

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"runtime"
	"testing"

	"github.com/blagojsk/ginkgo/internal/api"
	"github.com/blagojsk/ginkgo/internal/version"
)

func TestVersionEndpoint(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, v := range []string{"v1.2.3", ""} {
		srv := httptest.NewServer((&api.Server{Log: log, Version: v}).Handler())
		res, err := http.Get(srv.URL + "/version") // public: no key
		if err != nil {
			t.Fatal(err)
		}
		var got version.Info
		if err := json.NewDecoder(res.Body).Decode(&got); err != nil || res.StatusCode != 200 {
			t.Fatalf("GET /version: %d %v", res.StatusCode, err)
		}
		res.Body.Close()
		srv.Close()
		want := version.Get()
		if v != "" {
			want.Version = v
		}
		if got != want || got.Go != runtime.Version() {
			t.Errorf("version %q: got %+v, want %+v", v, got, want)
		}
	}
}
