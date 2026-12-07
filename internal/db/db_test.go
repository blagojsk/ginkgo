package db_test

import (
	"context"
	"strings"
	"testing"

	"github.com/blagojsk/ginkgo/internal/db"
	"github.com/blagojsk/ginkgo/internal/testdb"
)

func TestOpenFails(t *testing.T) {
	ctx := context.Background()
	if _, err := db.Open(ctx, "postgres://%zz", 4); err == nil || !strings.Contains(err.Error(), "parse database url") {
		t.Errorf("unparsable url: %v", err)
	}

	cfg, err := db.Config(testdb.URL(t), 4)
	testdb.Must(t, err)
	cfg.ConnConfig.Port, cfg.ConnConfig.Fallbacks = 1, nil
	if _, err := db.Connect(ctx, cfg); err == nil || !strings.Contains(err.Error(), "ping database") {
		t.Errorf("unreachable database: %v", err)
	}

	cfg, err = db.Config(testdb.URL(t), 4)
	testdb.Must(t, err)
	cfg.MaxConns = 0
	if _, err := db.Connect(ctx, cfg); err == nil {
		t.Error("a pool without connections")
	}
}

func TestConfig(t *testing.T) {
	cfg, err := db.Config(testdb.URL(t), 0)
	testdb.Must(t, err)
	if cfg.MaxConns < 1 || cfg.MinConns != min(2, cfg.MaxConns) ||
		cfg.ConnConfig.RuntimeParams["plan_cache_mode"] != "force_custom_plan" {
		t.Errorf("config: max %d min %d %v", cfg.MaxConns, cfg.MinConns, cfg.ConnConfig.RuntimeParams)
	}
}
