package main

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"kredit/internal/db"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivermigrate"
)

//go:embed runtime_roles.sql
var runtimeRoleBootstrap string

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:])
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "migrate:", err)
		os.Exit(1)
	}
}

// migrationLock serializes migration runs against one database. Its value is
// arbitrary but must never change.
const migrationLock int64 = 5729180422117

func run(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("migrate", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	migrationsPath := flags.String("migrations-dir", filepath.Join("db", "migrations"), "directory containing application migrations")
	budget := flags.Duration("timeout", 30*time.Minute, "longest time the whole run may take")
	if err := flags.Parse(args); err != nil {
		return fmt.Errorf("parse migration options: %w", err)
	}
	if *budget <= 0 {
		return errors.New("timeout must be positive")
	}
	commands := flags.Args()
	if len(commands) > 1 || (len(commands) == 1 && commands[0] != "down") {
		return errors.New("usage: migrate [--migrations-dir directory] [--timeout duration] [down]")
	}
	rollback := len(commands) == 1
	if rollback && (os.Getenv("ALLOW_DB_ROLLBACK") != "true" || (os.Getenv("APP_ENV") != "development" && os.Getenv("APP_ENV") != "test")) {
		return errors.New("rollback requires explicit authorization in development or test")
	}
	if strings.TrimSpace(*migrationsPath) == "" {
		return errors.New("migrations directory is required")
	}
	migrationsDir, err := filepath.Abs(*migrationsPath)
	if err != nil {
		return fmt.Errorf("resolve migrations directory: %w", err)
	}
	info, err := os.Stat(migrationsDir)
	if err != nil {
		return fmt.Errorf("read migrations directory: %w", err)
	}
	if !info.IsDir() {
		return errors.New("migrations path must be a directory")
	}
	databaseURL := strings.TrimSpace(os.Getenv("DATABASE_DIRECT_URL"))
	if databaseURL == "" {
		databaseURL = strings.TrimSpace(os.Getenv("DATABASE_URL"))
	}
	if databaseURL == "" {
		return errors.New("DATABASE_DIRECT_URL or DATABASE_URL is required for migrations")
	}
	config, err := connectionConfig(databaseURL)
	if err != nil {
		return err
	}
	ctx, cancelRun := context.WithTimeout(ctx, *budget)
	defer cancelRun()
	database := stdlib.OpenDB(*config)
	defer func() { _ = database.Close() }()
	// A migration run should fail fast when the database is unreachable
	// rather than hang a deploy step indefinitely.
	pingCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := database.PingContext(pingCtx); err != nil {
		return fmt.Errorf("connect to database: %w", err)
	}
	release, err := lockMigrations(ctx, database)
	if err != nil {
		return err
	}
	defer release()
	if err := goose.SetDialect("postgres"); err != nil {
		return err
	}
	if rollback {
		if err := goose.DownContext(ctx, database, migrationsDir); err != nil {
			return fmt.Errorf("roll back migration: %w", err)
		}
		fmt.Println("one application migration rolled back")
		return nil
	}
	// Migrations 195 onward grant functions to runtime roles. Provision only
	// their non-login identities here; schema/table privileges are installed
	// separately after migrations. Never run the full roles.sql before schema
	// creation, and never grant runtime roles migration privileges.
	if _, err := database.ExecContext(ctx, runtimeRoleBootstrap); err != nil {
		return fmt.Errorf("bootstrap runtime roles (ask the database administrator to pre-create kredit_app and kredit_worker when using a restricted migrator): %w", err)
	}
	if err := goose.UpContext(ctx, database, migrationsDir); err != nil {
		return fmt.Errorf("apply migrations: %w", err)
	}
	pool, err := dbpool(ctx, databaseURL)
	if err != nil {
		return fmt.Errorf("open job queue connection: %w", err)
	}
	defer pool.Close()
	riverMigrator, err := rivermigrate.New(riverpgxv5.New(pool.Raw()), &rivermigrate.Config{Schema: "jobs"})
	if err != nil {
		return err
	}
	if _, err := riverMigrator.Migrate(ctx, rivermigrate.DirectionUp, nil); err != nil {
		return fmt.Errorf("apply job queue migrations: %w", err)
	}
	fmt.Println("database migrations are up to date")
	return nil
}

// connectionConfig refuses, before anything is changed, the startup options that
// the job queue step refuses later. A migration that cannot get its table lock
// gives up after a minute: every request behind it is waiting too.
func connectionConfig(databaseURL string) (*pgx.ConnConfig, error) {
	config, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("parse database URL: %w", err)
	}
	if strings.TrimSpace(config.RuntimeParams["options"]) != "" {
		return nil, errors.New("database startup options are unsupported; use named connection parameters instead of options or PGOPTIONS")
	}
	if _, configured := config.RuntimeParams["lock_timeout"]; !configured {
		config.RuntimeParams["lock_timeout"] = "60000"
	}
	return config, nil
}

// lockMigrations waits for any other migration run to finish. The lock belongs
// to one connection, so a crashed run frees it.
func lockMigrations(ctx context.Context, database *sql.DB) (func(), error) {
	conn, err := database.Conn(ctx)
	if err != nil {
		return nil, fmt.Errorf("lock migrations: %w", err)
	}
	for waiting := false; ; waiting = true {
		var held bool
		if err := conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock($1)`, migrationLock).Scan(&held); err != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("lock migrations: %w", err)
		}
		if held {
			return func() {
				unlockCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				defer cancel()
				_, _ = conn.ExecContext(unlockCtx, `SELECT pg_advisory_unlock($1)`, migrationLock)
				_ = conn.Close()
			}, nil
		}
		if !waiting {
			fmt.Fprintln(os.Stderr, "migrate: waiting for another migration run to finish")
		}
		select {
		case <-ctx.Done():
			_ = conn.Close()
			return nil, fmt.Errorf("another migration run is still active: %w", ctx.Err())
		case <-time.After(time.Second):
		}
	}
}

func dbpool(ctx context.Context, databaseURL string) (*db.Pool, error) {
	return db.Open(ctx, databaseURL)
}
