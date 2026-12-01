package backup

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"slices"
	"testing"
)

// extra.cast is exported as its own JSON field and as the last CSV column.
func TestCastInExports(t *testing.T) {
	f := newFixture(t)
	f.exec(t, `UPDATE works SET extra = json_set(extra, '$.cast', json('["티모시 샬라메","=젠데이아"]')) WHERE id = 'w1'`)
	ex := exportOf(t, f.conn)
	w1, w2 := ex.Works[0], ex.Works[1]
	if !slices.Equal(w1.Cast, []string{"티모시 샬라메", "=젠데이아"}) || w2.Cast == nil || len(w2.Cast) != 0 {
		t.Fatalf("cast = %#v / %#v", w1.Cast, w2.Cast)
	}
	body, err := json.Marshal(ex)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(body, []byte(`"cast":[]`)) {
		t.Fatalf("JSON without empty cast: %s", body)
	}
	var buf bytes.Buffer
	if err := WriteCSV(&buf, ex); err != nil {
		t.Fatal(err)
	}
	rows, err := csv.NewReader(bytes.NewReader(buf.Bytes()[3:])).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if rows[0][19] != "rounds" || rows[0][20] != "cast" || rows[1][20] != "티모시 샬라메 / =젠데이아" || rows[2][20] != "" {
		t.Fatalf("csv cast = %q / %q / %q", rows[0], rows[1][20], rows[2][20])
	}
}
