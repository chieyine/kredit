package main

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/stdlib"
)

func TestStartupOptionsAreRefusedBeforeMigrating(t *testing.T) {
	const url = "postgres://kredit@127.0.0.1:1/kredit?sslmode=disable"
	if _, err := connectionConfig(url + "&options=-c%20role%3Dother"); err == nil || !strings.Contains(err.Error(), "options") {
		t.Fatalf("startup options accepted: %v", err)
	}
	t.Setenv("PGOPTIONS", "-c role=other")
	if _, err := connectionConfig(url); err == nil {
		t.Fatal("PGOPTIONS accepted")
	}
	t.Setenv("PGOPTIONS", "")
	config, err := connectionConfig(url)
	if err != nil || config.RuntimeParams["lock_timeout"] != "60000" {
		t.Fatalf("lock timeout missing: %v", err)
	}
	if config, err = connectionConfig(url + "&lock_timeout=5000"); err != nil || config.RuntimeParams["lock_timeout"] != "5000" {
		t.Fatalf("configured lock timeout replaced: %v", err)
	}
}

func TestMigrationRunsTakeTurns(t *testing.T) {
	if os.Getenv("KREDIT_INTEGRATION") != "1" || os.Getenv("DATABASE_URL") == "" {
		t.Skip("integration database required")
	}
	config, err := connectionConfig(os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	database := stdlib.OpenDB(*config)
	defer func() { _ = database.Close() }()
	release, err := lockMigrations(t.Context(), database)
	if err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if _, err = lockMigrations(short, database); err == nil {
		t.Fatal("two migration runs held the lock")
	}
	release()
	second, err := lockMigrations(t.Context(), database)
	if err != nil {
		t.Fatal(err)
	}
	second()
}
