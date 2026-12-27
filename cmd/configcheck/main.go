package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"kredit/internal/config"
	"kredit/internal/db"
	"kredit/internal/notifications"
	"kredit/internal/platformsettings"
	"kredit/internal/readiness"
	"kredit/internal/web"
)

func main() {
	stored := flag.Bool("stored", false, "include encrypted admin configuration from the database")
	otherEnvironment := flag.Bool("allow-nonproduction", false, "check an environment other than production")
	flag.Parse()
	if flag.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "unexpected argument %q; options start with a dash, for example -stored\n", flag.Arg(0))
		os.Exit(2)
	}
	// run owns the database connection, so it is closed before the process exits.
	if err := run(*stored, *otherEnvironment); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(stored, otherEnvironment bool) error {
	load := config.Load
	if stored {
		load = config.LoadBootstrap
	}
	cfg, err := load()
	if err != nil {
		return fmt.Errorf("production configuration rejected: %w", err)
	}
	// Most checks below apply to production only, so a missing APP_ENV would
	// otherwise pass as a certified release.
	if cfg.Environment != "production" && !otherEnvironment {
		return fmt.Errorf("production configuration rejected: APP_ENV is %q, not production", cfg.Environment)
	}
	var savedWhatsApp *platformsettings.NotificationConnector
	if stored {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		database, err := db.OpenAsRole(ctx, cfg.DatabaseURL, "kredit_app")
		if err != nil {
			return errors.New("runtime database configuration could not be read")
		}
		defer database.Close()
		settings := platformsettings.NewPostgresStore(database.Raw(), platformsettings.NewEncryptor(cfg.SettingsEncryptionKey), nil)
		cfg, err = config.ApplyStoredConnections(ctx, cfg, settings, "", nil)
		if err != nil {
			return fmt.Errorf("saved runtime configuration rejected: %w", err)
		}
		if savedWhatsApp, err = notifications.ResolveConnector(ctx, settings, notifications.ChannelWhatsApp); err != nil {
			return err
		}
		if err = checkRuntime(ctx, cfg, database); err != nil {
			return err
		}
	}
	report := readiness.EvaluateWith(cfg, savedWhatsApp)
	if !report.Ready {
		return fmt.Errorf("production readiness rejected; missing gates: %v", report.Missing)
	}
	fmt.Printf("configuration accepted for %s (%s); %d readiness gates passed\n", cfg.Environment, cfg.Version, len(report.Gates))
	return nil
}

// checkRuntime repeats what the API and the worker refuse to start without. Like
// their startup, it saves the default business policy if none exists yet.
func checkRuntime(ctx context.Context, cfg config.Config, api *db.Pool) error {
	worker, err := db.OpenAsRole(ctx, cfg.RiverDatabaseURL, "kredit_worker")
	if err != nil {
		return fmt.Errorf("worker database: %w", err)
	}
	defer worker.Close()
	for _, check := range []struct {
		name string
		pool *db.Pool
	}{{"application", api}, {"worker", worker}} {
		if err := check.pool.CheckSchema(ctx); err != nil {
			return fmt.Errorf("%s database schema: %w", check.name, err)
		}
		if err := check.pool.CheckPersistenceContract(ctx); err != nil {
			return fmt.Errorf("%s database contract: %w", check.name, err)
		}
	}
	runtime := web.NewRuntimeWithDB(cfg, api)
	defer func() { _ = runtime.Tracer.Shutdown(ctx) }()
	if len(runtime.ProviderFailures) > 0 {
		return fmt.Errorf("a configured provider could not start: %s", strings.Join(runtime.ProviderFailures, "; "))
	}
	if err := runtime.BusinessPolicies.ValidateStartup(ctx); err != nil {
		return fmt.Errorf("business policy: %w", err)
	}
	if !runtime.DurableDomainReady() {
		return errors.New("durable storage is not ready")
	}
	return nil
}
