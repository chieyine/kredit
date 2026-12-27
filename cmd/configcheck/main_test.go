package main

import (
	"strings"
	"testing"
)

func TestRunRejectsNonProductionWhenNotAllowed(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	t.Setenv("DATABASE_URL", "postgres://kredit:kredit@127.0.0.1:5432/kredit?sslmode=disable")
	t.Setenv("RIVER_DATABASE_URL", "postgres://kredit:kredit@127.0.0.1:5432/kredit?sslmode=disable")
	err := run(false, false)
	if err == nil || !strings.Contains(err.Error(), "not production") {
		t.Fatalf("expected non-production rejection, got: %v", err)
	}
}
