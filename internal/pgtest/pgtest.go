// Package pgtest gives each test its own migrated PostgreSQL database.
package pgtest

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/stivenlaiton20/settle/internal/embeddedpg"
	"github.com/stivenlaiton20/settle/internal/postgres"
)

var (
	server   *embeddedpg.Server
	sequence atomic.Int64
)

// Main starts one PostgreSQL server for the whole test binary. Call it from
// TestMain:
//
//	func TestMain(m *testing.M) { pgtest.Main(m) }
func Main(m *testing.M) {
	started, err := embeddedpg.Start(embeddedpg.Options{})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	server = started

	code := m.Run()
	if err := server.Stop(); err != nil {
		fmt.Fprintln(os.Stderr, "stopping PostgreSQL:", err)
	}
	os.Exit(code)
}

// NewPool creates a database nothing else uses, applies the migrations and
// returns a pool connected to it. Tests can then assert on whole-table facts
// such as "the ledger sums to zero" without seeing rows from another test.
func NewPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	if server == nil {
		t.Fatal("pgtest.Main was not called from TestMain")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	name := fmt.Sprintf("test_%d", sequence.Add(1))
	admin, err := pgx.Connect(ctx, server.URL)
	if err != nil {
		t.Fatalf("connecting to PostgreSQL: %v", err)
	}
	_, err = admin.Exec(ctx, "CREATE DATABASE "+name)
	admin.Close(ctx)
	if err != nil {
		t.Fatalf("creating database %s: %v", name, err)
	}

	target, err := url.Parse(server.URL)
	if err != nil {
		t.Fatalf("parsing server URL: %v", err)
	}
	target.Path = "/" + name

	pool, err := postgres.Open(ctx, target.String(), 0)
	if err != nil {
		t.Fatalf("opening %s: %v", name, err)
	}
	t.Cleanup(pool.Close)

	if _, err := postgres.Migrate(ctx, pool); err != nil {
		t.Fatalf("migrating %s: %v", name, err)
	}
	return pool
}
