// Package embeddedpg runs a real PostgreSQL server as a child process, for
// tests and for local development on machines without Docker.
//
// The ledger leans on behaviour that only PostgreSQL has: row locks,
// deferred constraint triggers, partial unique indexes. A fake or an
// in-memory substitute would let the tests pass against rules the real
// database does not enforce the same way, so the tests run against the real
// thing.
package embeddedpg

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	goruntime "runtime"
	"time"

	embeddedpostgres "github.com/fergusstrange/embedded-postgres"
)

const version = embeddedpostgres.V18

type Options struct {
	// Port to listen on. Zero picks a free one.
	Port uint32
	// DataDir keeps the database between runs. Empty means a temporary
	// directory that is removed when the server stops.
	DataDir string
	// Logger receives the server output. Nil discards it.
	Logger io.Writer
}

type Server struct {
	URL string

	postgres *embeddedpostgres.EmbeddedPostgres
	runtime  string
}

// Start unpacks PostgreSQL on first use, initialises a data directory if
// needed, and starts the server.
func Start(opts Options) (*Server, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return nil, err
	}
	binaries := filepath.Join(cache, "settle", "postgres-"+string(version))
	if err := os.MkdirAll(binaries, 0o755); err != nil {
		return nil, err
	}

	runtime, err := os.MkdirTemp("", "settle-pg-")
	if err != nil {
		return nil, err
	}

	port := opts.Port
	if port == 0 {
		if port, err = freePort(); err != nil {
			return nil, err
		}
	}
	logger := opts.Logger
	if logger == nil {
		logger = io.Discard
	}

	cfg := embeddedpostgres.DefaultConfig().
		Version(version).
		Port(port).
		BinariesPath(binaries).
		RuntimePath(runtime).
		StartTimeout(90 * time.Second).
		Logger(logger)
	if opts.DataDir != "" {
		cfg = cfg.DataPath(opts.DataDir)
	} else {
		// A database that is deleted on exit has nothing to protect from a
		// crash, so there is no reason to wait for the disk.
		cfg = cfg.StartParameters(map[string]string{
			"fsync":              "off",
			"synchronous_commit": "off",
			"full_page_writes":   "off",
		})
	}

	// Test binaries for different packages start at the same moment and
	// share the unpacked binaries. Without the lock, the second one could
	// find them half written.
	release, err := lock(filepath.Join(binaries, ".starting"))
	if err != nil {
		return nil, err
	}
	postgres := embeddedpostgres.NewDatabase(cfg)
	err = postgres.Start()
	if err == nil {
		err = markUnpacked(binaries)
	}
	release()
	if err != nil {
		os.RemoveAll(runtime)
		return nil, fmt.Errorf("starting embedded PostgreSQL: %w", err)
	}

	return &Server{
		URL:      cfg.GetConnectionURL() + "?sslmode=disable",
		postgres: postgres,
		runtime:  runtime,
	}, nil
}

func (s *Server) Stop() error {
	err := s.postgres.Stop()
	return errors.Join(err, os.RemoveAll(s.runtime))
}

// markUnpacked works around how the library decides whether the binaries
// are already in place: it looks for bin/pg_ctl. On Windows that file is
// pg_ctl.exe, so the check never passes and every start unpacks the archive
// again, over files that a server started by another test binary has open.
// An empty bin/pg_ctl makes the check pass; Windows still runs pg_ctl.exe.
func markUnpacked(binaries string) error {
	if goruntime.GOOS != "windows" {
		return nil
	}
	marker, err := os.OpenFile(filepath.Join(binaries, "bin", "pg_ctl"), os.O_CREATE|os.O_RDONLY, 0o644)
	if err != nil {
		return err
	}
	return marker.Close()
}

func freePort() (uint32, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer listener.Close()
	return uint32(listener.Addr().(*net.TCPAddr).Port), nil
}

// lock is a cross-process mutex built on the one filesystem operation that
// is atomic everywhere: creating a directory. A lock left behind by a
// process that was killed is taken over once it is clearly stale.
func lock(path string) (release func(), err error) {
	const (
		stale   = 3 * time.Minute
		timeout = 5 * time.Minute
	)
	deadline := time.Now().Add(timeout)
	for {
		err := os.Mkdir(path, 0o755)
		if err == nil {
			return func() { os.Remove(path) }, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		if info, statErr := os.Stat(path); statErr == nil && time.Since(info.ModTime()) > stale {
			os.Remove(path)
			continue
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("timed out waiting for %s", path)
		}
		time.Sleep(200 * time.Millisecond)
	}
}
