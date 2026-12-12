package googlesqlite_test

import (
	"context"
	"database/sql"
	"reflect"
	"testing"
)

// TestScriptVariableImplicitColumnName checks that a script variable
// selected without an alias names its column after the variable, as in
// BigQuery, where `SELECT snapshot_updated` returns a column named
// snapshot_updated (the implicit alias of a path expression is its last
// identifier). The driver substitutes the variable's value into the
// query text, and a bare `(TRUE)` would get a generated name instead,
// so a client reading the row by field name failed with a KeyError.
func TestScriptVariableImplicitColumnName(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		query string
		want  []string
	}{
		{
			name:  "bare variable",
			query: "DECLARE snapshot_updated BOOL DEFAULT TRUE; SELECT snapshot_updated",
			want:  []string{"snapshot_updated"},
		},
		{
			name: "variable after aliased expressions",
			query: `DECLARE snapshot_updated BOOL DEFAULT FALSE;
DECLARE event_count INT64 DEFAULT 3;
DECLARE transaction_count INT64 DEFAULT 5;
BEGIN
  BEGIN TRANSACTION;
  SET snapshot_updated = TRUE;
  COMMIT TRANSACTION;
EXCEPTION WHEN ERROR THEN
  ROLLBACK TRANSACTION;
  RAISE;
END;
SELECT
  IF(snapshot_updated, event_count, 0) AS n_alerts,
  IF(snapshot_updated, transaction_count, 0) AS n_transactions,
  snapshot_updated;`,
			want: []string{"n_alerts", "n_transactions", "snapshot_updated"},
		},
		{
			name:  "name keeps the spelling of the reference",
			query: "DECLARE flag BOOL DEFAULT TRUE; SELECT Flag",
			want:  []string{"Flag"},
		},
		{
			name:  "explicit alias wins",
			query: "DECLARE x INT64 DEFAULT 1; SELECT x AS y",
			want:  []string{"y"},
		},
		{
			name:  "struct field takes the field name",
			query: "DECLARE s STRUCT<a INT64> DEFAULT STRUCT(1 AS a); SELECT s.a",
			want:  []string{"a"},
		},
		{
			name:  "variable in a subquery",
			query: "DECLARE x INT64 DEFAULT 1; SELECT x FROM (SELECT x)",
			want:  []string{"x"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db, err := sql.Open("googlesqlite", ":memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			ctx := context.Background()
			conn, err := db.Conn(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			rows, err := conn.QueryContext(ctx, tc.query)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			got, err := rows.Columns()
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("columns = %q, want %q", got, tc.want)
			}
		})
	}

	// An expression over a variable is not a bare reference: it keeps a
	// generated name, as in BigQuery (f0_).
	t.Run("expression keeps a generated name", func(t *testing.T) {
		t.Parallel()
		db, err := sql.Open("googlesqlite", ":memory:")
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		rows, err := db.QueryContext(context.Background(), "DECLARE x INT64 DEFAULT 1; SELECT x + 1")
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		got, err := rows.Columns()
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || got[0] == "x" {
			t.Fatalf("columns = %q, want one generated name", got)
		}
	})
}
