package googlesqlite_test

import (
	"context"
	"database/sql"
	"testing"
)

// TestCreateTableAsSelectIfNotExists checks that CREATE TABLE IF NOT EXISTS
// ... AS SELECT on an existing table has no effect, as the GoogleSQL and
// BigQuery DDL references define for IF NOT EXISTS: it must neither fail
// nor add the query's rows to the table.
func TestCreateTableAsSelectIfNotExists(t *testing.T) {
	t.Parallel()
	db, err := sql.Open("googlesqlite", ":memory:?_test=ctas_if_not_exists")
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer db.Close()
	ctx := context.Background()

	const ctas = "CREATE TABLE IF NOT EXISTS hist AS SELECT 'a' AS id, CAST('1.5' AS FLOAT64) AS alert_score"
	if _, err := db.ExecContext(ctx, ctas); err != nil {
		t.Fatalf("first %q: %v", ctas, err)
	}
	if _, err := db.ExecContext(ctx, ctas); err != nil {
		t.Fatalf("second %q on an existing table should be a no-op, got: %v", ctas, err)
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO hist SELECT 'b', CAST('2.5' AS FLOAT64)"); err != nil {
		t.Fatalf("INSERT after the no-op CTAS: %v", err)
	}
	rows, err := db.QueryContext(ctx, "SELECT id, alert_score FROM hist ORDER BY id")
	if err != nil {
		t.Fatalf("SELECT: %v", err)
	}
	defer rows.Close()
	type row struct {
		id    string
		score float64
	}
	var got []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.score); err != nil {
			t.Fatalf("Scan: %v", err)
		}
		got = append(got, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	want := []row{{"a", 1.5}, {"b", 2.5}}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("got %v, want %v", got, want)
	}

	// Without IF NOT EXISTS, creating an existing table must still fail.
	if _, err := db.ExecContext(ctx, "CREATE TABLE hist AS SELECT 'c' AS id, CAST('3.5' AS FLOAT64) AS alert_score"); err == nil {
		t.Fatal("CREATE TABLE AS SELECT (no IF NOT EXISTS) of an existing table should error, got nil")
	}
}
