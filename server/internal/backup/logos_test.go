package backup

import (
	"database/sql"
	"os"
	"path/filepath"
	"slices"
	"testing"

	_ "modernc.org/sqlite"
)

// Provider logos are stored like artwork and must survive a backup and restore.
func TestLogosInBackup(t *testing.T) {
	f := newFixture(t)
	logo := f.image(t, "netflix-logo")
	f.exec(t, `INSERT INTO watch_providers (id, name, logo_source, logo_path) VALUES (8, 'Netflix', 'https://image.tmdb.org/t/p/w154/n.jpg', 'images/`+logo+`'), (9, 'No Logo', NULL, NULL)`)
	zipPath := f.backup(t)
	if !slices.Contains(zipNames(t, zipPath), "images/"+logo) {
		t.Fatal("logo not in backup")
	}
	target := t.TempDir()
	if _, err := Restore(t.Context(), zipPath, target); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(target, "images", logo)); err != nil || string(data) != "netflix-logo" {
		t.Fatalf("restored logo: %q, %v", data, err)
	}
}

// Restore reads image references before migrating, so a snapshot from before
// watch_providers existed must still list its artwork.
func TestReferencedImagesOnOldSchema(t *testing.T) {
	conn, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "old.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Exec(`CREATE TABLE works (poster_path TEXT, backdrop_path TEXT);
		INSERT INTO works VALUES ('images/` + "0000000000000000000000000000000000000000000000000000000000000001" + `.jpg', NULL)`); err != nil {
		t.Fatal(err)
	}
	refs, err := referencedImages(t.Context(), conn)
	if err != nil || len(refs) != 1 {
		t.Fatalf("refs = %v, %v", refs, err)
	}
}
