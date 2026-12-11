package googlesqlite_test

import (
	"context"
	"database/sql"
	"reflect"
	"strings"
	"testing"
)

// TestScriptRowCount checks the @@row_count system variable. Per the
// BigQuery system-variables reference
// (docs.cloud.google.com/bigquery/docs/reference/system-variables), it
// is the INT64 number of rows the previous statement of the script
// inserted, updated or deleted when that statement is DML (the rows
// inserted, updated and deleted together for MERGE), and NULL
// otherwise. It is read-only.
func TestScriptRowCount(t *testing.T) {
	t.Parallel()
	setup := []string{
		"CREATE TABLE rc_t (id INT64, state STRING)",
		"INSERT INTO rc_t (id, state) VALUES (1, 'guard'), (2, 'a'), (3, 'b')",
		"CREATE TABLE rc_src (id INT64, state STRING)",
		"INSERT INTO rc_src (id, state) VALUES (3, 'c'), (4, 'd'), (5, 'e')",
	}
	cases := []struct {
		name    string
		query   string
		want    [][]any
		wantErr string
	}{
		{
			name:  "NULL before any statement",
			query: "SELECT @@row_count",
			want:  [][]any{{nil}},
		},
		{
			name:  "INSERT",
			query: "INSERT INTO rc_t (id, state) VALUES (10, 'x'), (11, 'y'); SELECT @@row_count",
			want:  [][]any{{int64(2)}},
		},
		{
			name:  "UPDATE",
			query: "UPDATE rc_t SET state = 'z' WHERE id >= 2; SELECT @@row_count",
			want:  [][]any{{int64(2)}},
		},
		{
			name:  "UPDATE matching no row",
			query: "UPDATE rc_t SET state = 'z' WHERE id = 99; SELECT @@row_count",
			want:  [][]any{{int64(0)}},
		},
		{
			name:  "DELETE",
			query: "DELETE FROM rc_t WHERE TRUE; SELECT @@row_count",
			want:  [][]any{{int64(3)}},
		},
		{
			name: "MERGE adds inserted, updated and deleted rows",
			query: "MERGE rc_t T USING rc_src S ON T.id = S.id " +
				"WHEN MATCHED THEN UPDATE SET state = S.state " +
				"WHEN NOT MATCHED THEN INSERT (id, state) VALUES (S.id, S.state); " +
				"SELECT @@row_count",
			want: [][]any{{int64(3)}},
		},
		{
			name:  "a non-DML statement resets it to NULL",
			query: "UPDATE rc_t SET state = 'z' WHERE TRUE; SELECT 1; SELECT @@row_count",
			want:  [][]any{{nil}},
		},
		{
			name:  "SET reads it",
			query: "DECLARE n INT64; DELETE FROM rc_t WHERE id = 1; SET n = @@row_count; SELECT n",
			want:  [][]any{{int64(1)}},
		},
		{
			name:  "DML inside a block",
			query: "IF TRUE THEN UPDATE rc_t SET state = 'w' WHERE id <= 2; END IF; SELECT @@row_count",
			want:  [][]any{{int64(2)}},
		},
		{
			name:  "IF condition reads it",
			query: "DECLARE r STRING; UPDATE rc_t SET state = 'w' WHERE id = 1; IF @@row_count = 1 THEN SET r = 'one'; ELSE SET r = 'other'; END IF; SELECT r",
			want:  [][]any{{"one"}},
		},
		{
			name:  "ASSERT on it holds",
			query: "UPDATE rc_t SET state = 'published' WHERE id = 1; ASSERT @@row_count = 1 AS 'publication state must contain exactly one guard row'; SELECT state FROM rc_t WHERE id = 1",
			want:  [][]any{{"published"}},
		},
		{
			name:    "ASSERT on it fails and stops the script",
			query:   "UPDATE rc_t SET state = 'published' WHERE id = 99; ASSERT @@row_count = 1 AS 'publication state must contain exactly one guard row'; SELECT 'not reached'",
			wantErr: "publication state must contain exactly one guard row",
		},
		{
			name:    "it is read-only",
			query:   "SET @@row_count = 1",
			wantErr: "read-only",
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
			for _, q := range setup {
				if _, err := conn.ExecContext(ctx, q); err != nil {
					t.Fatalf("setup %q: %v", q, err)
				}
			}
			got, err := queryRowCountRows(ctx, conn, tc.query)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("got error %v, want one containing %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("query: %v", err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

// TestScriptRowCountNotCarriedAcrossCalls checks that @@row_count does
// not leak from one script into the next on the same connection: each
// call is a script of its own, like a BigQuery job.
func TestScriptRowCountNotCarriedAcrossCalls(t *testing.T) {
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
	for _, q := range []string{
		"CREATE TABLE rc_c (id INT64)",
		"INSERT INTO rc_c (id) VALUES (1), (2)",
	} {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			t.Fatalf("%q: %v", q, err)
		}
	}
	got, err := queryRowCountRows(ctx, conn, "SELECT @@row_count")
	if err != nil {
		t.Fatal(err)
	}
	if want := [][]any{{nil}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func queryRowCountRows(ctx context.Context, conn *sql.Conn, query string) ([][]any, error) {
	rows, err := conn.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	var got [][]any
	for rows.Next() {
		row := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range row {
			ptrs[i] = &row[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		got = append(got, row)
	}
	return got, rows.Err()
}
