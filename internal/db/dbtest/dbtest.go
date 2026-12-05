// Package dbtest provisions the throwaway PostgreSQL instance used by the
// integration tests of internal/db and the dual-mode wiring tests of the rest
// of the module.
//
// The tests share one podman container so a `go test ./...` run never starts
// more than one database. Each package asks for its own database name, so the
// packages that run in parallel cannot truncate each other's rows.
package dbtest

import (
	"context"
	"database/sql"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"

	_ "github.com/lib/pq"
)

// Container settings of the shared test database.
const (
	// ContainerName is the podman container the tests reuse.
	ContainerName = "mantaraya-test-pg"
	// Image is the image of a missing container.
	Image = "postgres:16-alpine"
	// User and Password are the credentials of the container.
	User     = "postgres"
	Password = "pg"
	// Port is the host port the container publishes.
	Port = "55432"
)

const (
	connectTimeout = 10 * time.Second
	readinessWait  = 2 * time.Minute
	retryInterval  = 500 * time.Millisecond
)

// safeDatabase bounds the database names the helper creates, so the name can
// never become part of an argument other than the DSN.
var safeDatabase = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// Ensure makes sure the shared container is running and that database exists,
// and returns the DSN to connect to it. An error means the integration tests
// cannot run: the caller skips with the message.
func Ensure(ctx context.Context, database string) (string, error) {
	if !safeDatabase.MatchString(database) {
		return "", fmt.Errorf("dbtest: invalid database name %q", database)
	}
	if _, err := exec.LookPath("podman"); err != nil {
		return "", fmt.Errorf("podman is not installed: %w", err)
	}
	if err := ensureContainer(ctx); err != nil {
		return "", err
	}

	readyCtx, cancel := context.WithTimeout(ctx, readinessWait)
	defer cancel()
	if err := waitReady(readyCtx); err != nil {
		return "", err
	}
	if err := ensureDatabase(ctx, database); err != nil {
		return "", err
	}
	return dsn(database), nil
}

// ensureContainer starts the shared container, creating it when it is missing.
func ensureContainer(ctx context.Context) error {
	if containerExists(ctx) {
		return startContainer(ctx)
	}
	if _, err := podman(ctx, "run", "-d",
		"--name", ContainerName,
		"-e", "POSTGRES_PASSWORD="+Password,
		"-p", "127.0.0.1:"+Port+":5432",
		Image); err != nil {
		// A parallel test process may have created the container between the
		// existence check and the run.
		if containerExists(ctx) {
			return startContainer(ctx)
		}
		return fmt.Errorf("dbtest: start container %s: %w", ContainerName, err)
	}
	return nil
}

// startContainer starts an existing container. Starting a running container is
// a no-op, so the call is safe from any process.
func startContainer(ctx context.Context) error {
	if _, err := podman(ctx, "start", ContainerName); err != nil {
		return fmt.Errorf("dbtest: start the existing container %s: %w", ContainerName, err)
	}
	return nil
}

// containerExists reports whether the named container exists, running or not.
func containerExists(ctx context.Context) bool {
	return exec.CommandContext(ctx, "podman", "container", "exists", ContainerName).Run() == nil
}

// podman runs one podman command, folding its output into the error.
func podman(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "podman", args...)
	out, err := cmd.CombinedOutput()
	text := strings.TrimSpace(string(out))
	if err != nil {
		if text != "" {
			return text, fmt.Errorf("%w: %s", err, text)
		}
		return text, err
	}
	return text, nil
}

// waitReady retries a ping of the postgres maintenance database until it
// answers or ctx ends. The container needs a few seconds on first start.
func waitReady(ctx context.Context) error {
	var lastErr error
	for {
		pingCtx, cancel := context.WithTimeout(ctx, connectTimeout)
		db, err := sql.Open("postgres", dsn("postgres"))
		if err == nil {
			err = db.PingContext(pingCtx)
			db.Close()
		}
		cancel()
		if err == nil {
			return nil
		}
		lastErr = err

		select {
		case <-ctx.Done():
			return fmt.Errorf("dbtest: the test PostgreSQL did not become ready: %w (%v)", ctx.Err(), lastErr)
		case <-time.After(retryInterval):
		}
	}
}

// ensureDatabase creates database when the container does not have it yet.
func ensureDatabase(ctx context.Context, database string) error {
	db, err := sql.Open("postgres", dsn("postgres"))
	if err != nil {
		return fmt.Errorf("dbtest: open the maintenance database: %w", err)
	}
	defer db.Close()

	var exists bool
	if err := db.QueryRowContext(ctx,
		"SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)", database).Scan(&exists); err != nil {
		return fmt.Errorf("dbtest: look up database %q: %w", database, err)
	}
	if exists {
		return nil
	}
	if _, err := db.ExecContext(ctx, `CREATE DATABASE "`+database+`"`); err != nil {
		// Another process may have created it since the lookup.
		if existsAfter, lookupErr := databaseExists(ctx, db, database); lookupErr == nil && existsAfter {
			return nil
		}
		return fmt.Errorf("dbtest: create database %q: %w", database, err)
	}
	return nil
}

// databaseExists re-reads the existence of database.
func databaseExists(ctx context.Context, db *sql.DB, database string) (bool, error) {
	var exists bool
	err := db.QueryRowContext(ctx,
		"SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)", database).Scan(&exists)
	return exists, err
}

// dsn builds the connection string of database on the shared container.
func dsn(database string) string {
	return fmt.Sprintf("postgres://%s:%s@127.0.0.1:%s/%s?sslmode=disable&connect_timeout=10",
		User, Password, Port, database)
}
