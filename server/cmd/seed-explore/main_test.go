package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestRunDoesNotReplaceExistingDatabase(t *testing.T) {
	t.Chdir("../..")
	dir := t.TempDir()
	path := filepath.Join(dir, "library.db")
	if err := os.WriteFile(path, []byte("existing file"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := run(t.Context(), dir, 1); !errors.Is(err, os.ErrExist) {
		t.Fatalf("want existing database refusal, got %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "existing file" {
		t.Fatalf("existing file was changed: %q, %v", got, err)
	}
}
