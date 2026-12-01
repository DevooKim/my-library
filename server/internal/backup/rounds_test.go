package backup

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"

	"my-library/server/internal/db"
)

// Rounds survive a ZIP backup and appear in JSON and CSV exports, each under its own work.
func TestRoundsInBackupAndExports(t *testing.T) {
	f := newFixture(t)
	// w1 is done and rated, so the trigger already made round 1; w2 (wishlist) has none.
	f.exec(t, `INSERT INTO rounds (id, work_id, number, finished_at, rating, platform, request_id, created_at, updated_at)
VALUES ('r2', 'w1', 2, '2026-03-01', 10, '극장', 'req-a', '2026-03-01T00:00:00.000Z', '2026-03-01T00:00:00.000Z')`)

	ex := exportOf(t, f.conn)
	w1, w2 := ex.Works[0], ex.Works[1]
	if len(w1.Rounds) != 2 || w1.Rounds[0].Number != 1 || *w1.Rounds[0].FinishedAt != "2026-01-03" || *w1.Rounds[0].Rating != 9 ||
		w1.Rounds[1].Number != 2 || *w1.Rounds[1].Platform != "극장" || *w1.Rounds[1].Rating != 10 {
		t.Fatalf("w1 rounds = %+v", w1.Rounds)
	}
	if w2.Rounds == nil || len(w2.Rounds) != 0 {
		t.Fatalf("w2 rounds = %#v; want []", w2.Rounds)
	}
	body, err := json.Marshal(ex)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(body, []byte(`"rounds":[]`)) || bytes.Contains(body, []byte("req-a")) {
		t.Fatalf("JSON rounds: %s", body)
	}

	var buf bytes.Buffer
	if err := WriteCSV(&buf, ex); err != nil {
		t.Fatal(err)
	}
	rows, err := csv.NewReader(bytes.NewReader(buf.Bytes()[3:])).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	// Existing columns keep their positions; rounds is appended last.
	if len(rows[0]) != 21 || rows[0][18] != "updatedAt" || rows[0][19] != "rounds" || rows[1][7] != "9" || rows[1][12] != "2026-01-03" {
		t.Fatalf("csv header/row = %q / %q", rows[0], rows[1])
	}
	const want = `[{"number":1,"finishedAt":"2026-01-03","rating":9,"platform":null},{"number":2,"finishedAt":"2026-03-01","rating":10,"platform":"극장"}]`
	if rows[1][19] != want || rows[2][19] != "[]" {
		t.Fatalf("csv rounds = %q / %q", rows[1][19], rows[2][19])
	}

	zipPath := f.backup(t)
	target := filepath.Join(t.TempDir(), "restored")
	m, err := Restore(t.Context(), zipPath, target)
	if err != nil {
		t.Fatal(err)
	}
	if m.Rounds != 2 {
		t.Fatalf("manifest rounds = %d", m.Rounds)
	}
	restored, err := db.Open(t.Context(), filepath.Join(target, DBName))
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	if got := exportOf(t, restored); !reflect.DeepEqual(ex, got) {
		t.Fatalf("restored export differs:\n%+v\n%+v", ex.Works[0].Rounds, got.Works[0].Rounds)
	}
	var requestID string
	if err := restored.QueryRow(`SELECT request_id FROM rounds WHERE work_id = 'w1' AND number = 2`).Scan(&requestID); err != nil || requestID != "req-a" {
		t.Fatalf("restored request id = %q, %v", requestID, err)
	}
}
