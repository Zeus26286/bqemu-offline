package googlesqlite_test

import (
	"context"
	"database/sql"
	"reflect"
	"strings"
	"testing"
	"time"
)

// TestScriptControlFlow checks that the procedural-language statements
// run their bodies: IF / ELSEIF / ELSE, CASE, WHILE, LOOP, REPEAT,
// FOR ... IN, BREAK / LEAVE, CONTINUE / ITERATE and labels. The
// semantics follow the BigQuery procedural-language reference
// (docs.cloud.google.com/bigquery/docs/reference/standard-sql/procedural-language).
func TestScriptControlFlow(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		setup []string
		query string
		args  []any
		want  [][]any
	}{
		{
			name:  "IF TRUE runs the THEN body",
			query: "DECLARE x INT64 DEFAULT 0; IF TRUE THEN SET x = 3; END IF; SELECT x",
			want:  [][]any{{int64(3)}},
		},
		{
			name:  "IF FALSE skips the THEN body",
			query: "DECLARE x INT64 DEFAULT 0; IF FALSE THEN SET x = 3; END IF; SELECT x",
			want:  [][]any{{int64(0)}},
		},
		{
			name:  "ELSEIF runs the first matching branch",
			query: "DECLARE x INT64 DEFAULT 0; IF 1 = 2 THEN SET x = 1; ELSEIF 2 = 2 THEN SET x = 2; ELSEIF TRUE THEN SET x = 3; ELSE SET x = 4; END IF; SELECT x",
			want:  [][]any{{int64(2)}},
		},
		{
			name:  "ELSE runs when no condition holds",
			query: "DECLARE x INT64 DEFAULT 0; IF FALSE THEN SET x = 1; ELSE SET x = 4; END IF; SELECT x",
			want:  [][]any{{int64(4)}},
		},
		{
			name:  "NULL condition is not TRUE",
			query: "DECLARE x INT64; IF x > 0 THEN SET x = 1; ELSE SET x = 2; END IF; SELECT x",
			want:  [][]any{{int64(2)}},
		},
		{
			name:  "condition reads variables and tables",
			setup: []string{"CREATE TABLE sc_t1 (id INT64)", "INSERT INTO sc_t1 (id) VALUES (1), (2)"},
			query: "DECLARE n INT64 DEFAULT 1; IF (SELECT COUNT(*) FROM sc_t1) > n THEN SET n = 10; END IF; SELECT n",
			want:  [][]any{{int64(10)}},
		},
		{
			name:  "DML inside IF",
			setup: []string{"CREATE TABLE sc_t2 (id INT64)"},
			query: "IF TRUE THEN INSERT INTO sc_t2 (id) VALUES (5); END IF; SELECT id FROM sc_t2",
			want:  [][]any{{int64(5)}},
		},
		{
			name:  "SELECT inside IF is the script result",
			query: "IF TRUE THEN SELECT 42 AS v; END IF",
			want:  [][]any{{int64(42)}},
		},
		{
			name:  "nested IF",
			query: "DECLARE x INT64 DEFAULT 0; IF TRUE THEN IF FALSE THEN SET x = 1; ELSE SET x = 2; END IF; END IF; SELECT x",
			want:  [][]any{{int64(2)}},
		},
		{
			name:  "BEGIN ... END inside IF",
			query: "DECLARE x INT64 DEFAULT 0; IF TRUE THEN BEGIN SET x = 7; END; END IF; SELECT x",
			want:  [][]any{{int64(7)}},
		},
		{
			name:  "simple CASE",
			query: "DECLARE x STRING DEFAULT ''; CASE 2 WHEN 1 THEN SET x = 'one'; WHEN 2 THEN SET x = 'two'; ELSE SET x = 'other'; END CASE; SELECT x",
			want:  [][]any{{"two"}},
		},
		{
			name:  "searched CASE falls back to ELSE",
			query: "DECLARE x STRING DEFAULT ''; CASE WHEN 1 > 2 THEN SET x = 'a'; ELSE SET x = 'b'; END CASE; SELECT x",
			want:  [][]any{{"b"}},
		},
		{
			name:  "WHILE",
			query: "DECLARE x INT64 DEFAULT 0; WHILE x < 5 DO SET x = x + 1; END WHILE; SELECT x",
			want:  [][]any{{int64(5)}},
		},
		{
			name:  "WHILE with a false condition never runs",
			query: "DECLARE x INT64 DEFAULT 0; WHILE FALSE DO SET x = 1; END WHILE; SELECT x",
			want:  [][]any{{int64(0)}},
		},
		{
			name:  "LOOP with BREAK",
			query: "DECLARE x INT64 DEFAULT 0; LOOP SET x = x + 1; IF x >= 4 THEN BREAK; END IF; END LOOP; SELECT x",
			want:  [][]any{{int64(4)}},
		},
		{
			name:  "LEAVE exits the loop",
			query: "DECLARE x INT64 DEFAULT 0; WHILE TRUE DO SET x = x + 1; IF x = 2 THEN LEAVE; END IF; END WHILE; SELECT x",
			want:  [][]any{{int64(2)}},
		},
		{
			name:  "CONTINUE skips the rest of the body",
			query: "DECLARE s INT64 DEFAULT 0; DECLARE i INT64 DEFAULT 0; WHILE i < 10 DO SET i = i + 1; IF MOD(i, 2) = 0 THEN CONTINUE; END IF; SET s = s + i; END WHILE; SELECT s",
			want:  [][]any{{int64(25)}},
		},
		{
			name:  "ITERATE is CONTINUE",
			query: "DECLARE s INT64 DEFAULT 0; DECLARE i INT64 DEFAULT 0; WHILE i < 4 DO SET i = i + 1; IF i = 2 THEN ITERATE; END IF; SET s = s + i; END WHILE; SELECT s",
			want:  [][]any{{int64(8)}},
		},
		{
			name:  "REPEAT runs until the condition holds",
			query: "DECLARE x INT64 DEFAULT 0; REPEAT SET x = x + 2; UNTIL x >= 5 END REPEAT; SELECT x",
			want:  [][]any{{int64(6)}},
		},
		{
			name:  "REPEAT runs its body at least once",
			query: "DECLARE x INT64 DEFAULT 0; REPEAT SET x = x + 1; UNTIL TRUE END REPEAT; SELECT x",
			want:  [][]any{{int64(1)}},
		},
		{
			name:  "labeled BREAK exits the outer loop",
			query: "DECLARE x INT64 DEFAULT 0; outer_loop: LOOP LOOP SET x = x + 1; IF x >= 3 THEN BREAK outer_loop; END IF; END LOOP; END LOOP outer_loop; SELECT x",
			want:  [][]any{{int64(3)}},
		},
		{
			name:  "labeled CONTINUE continues the outer loop",
			query: "DECLARE s INT64 DEFAULT 0; DECLARE i INT64 DEFAULT 0; outer_loop: WHILE i < 3 DO SET i = i + 1; LOOP SET s = s + 1; CONTINUE outer_loop; END LOOP; END WHILE outer_loop; SELECT s",
			want:  [][]any{{int64(3)}},
		},
		{
			name:  "FOR ... IN iterates over the rows",
			query: "DECLARE s INT64 DEFAULT 0; FOR r IN (SELECT n FROM UNNEST([1, 2, 3, 4]) AS n) DO SET s = s + r.n; END FOR; SELECT s",
			want:  [][]any{{int64(10)}},
		},
		{
			name:  "FOR ... IN over an empty query",
			query: "DECLARE s INT64 DEFAULT 0; FOR r IN (SELECT n FROM UNNEST(CAST([] AS ARRAY<INT64>)) AS n) DO SET s = s + 1; END FOR; SELECT s",
			want:  [][]any{{int64(0)}},
		},
		{
			name:  "loop body with DML",
			setup: []string{"CREATE TABLE sc_t3 (a INT64)"},
			query: "DECLARE i INT64 DEFAULT 0; WHILE i < 3 DO INSERT INTO sc_t3 (a) VALUES (i); SET i = i + 1; END WHILE; SELECT COUNT(*), SUM(a) FROM sc_t3",
			want:  [][]any{{int64(3), int64(3)}},
		},
		{
			name:  "positional parameters inside and after IF",
			query: "DECLARE x INT64 DEFAULT 0; IF ? > 0 THEN SET x = ?; END IF; SELECT x + ?",
			args:  []any{int64(1), int64(5), int64(100)},
			want:  [][]any{{int64(105)}},
		},
		{
			name:  "named parameter in a condition",
			query: "DECLARE x INT64 DEFAULT 0; IF @flag THEN SET x = 1; END IF; SELECT x",
			args:  []any{sql.Named("flag", true)},
			want:  [][]any{{int64(1)}},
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
			for _, q := range tc.setup {
				if _, err := conn.ExecContext(ctx, q); err != nil {
					t.Fatalf("setup %q: %v", q, err)
				}
			}
			rows, err := conn.QueryContext(ctx, tc.query, tc.args...)
			if err != nil {
				t.Fatalf("query: %v", err)
			}
			defer rows.Close()
			cols, err := rows.Columns()
			if err != nil {
				t.Fatal(err)
			}
			var got [][]any
			for rows.Next() {
				row := make([]any, len(cols))
				ptrs := make([]any, len(cols))
				for i := range row {
					ptrs[i] = &row[i]
				}
				if err := rows.Scan(ptrs...); err != nil {
					t.Fatal(err)
				}
				got = append(got, row)
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

// TestScriptControlFlowExec checks that a block run through ExecContext
// keeps its effect for the next statement on the connection.
func TestScriptControlFlowExec(t *testing.T) {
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
	if _, err := conn.ExecContext(ctx, "DECLARE x INT64 DEFAULT 0; IF TRUE THEN SET x = 3; END IF"); err != nil {
		t.Fatal(err)
	}
	var got int64
	if err := conn.QueryRowContext(ctx, "SELECT x").Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != 3 {
		t.Fatalf("got %d, want 3", got)
	}
}

// TestScriptControlFlowErrors checks the errors of misplaced or failing
// control-flow statements.
func TestScriptControlFlowErrors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		query string
		want  string
	}{
		{
			name:  "error in a body",
			query: "IF TRUE THEN SELECT ERROR('boom'); END IF",
			want:  "boom",
		},
		{
			name:  "error in a condition",
			query: "IF ERROR('bad condition') THEN SELECT 1; END IF",
			want:  "bad condition",
		},
		{
			name:  "SET of an undeclared variable in a body",
			query: "IF TRUE THEN SET nope = 1; END IF",
			want:  "Undeclared variable: nope",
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
			rows, err := db.QueryContext(ctx, tc.query)
			if err == nil {
				for rows.Next() {
				}
				err = rows.Err()
				rows.Close()
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got error %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

// TestScriptReleasesIntermediateRows checks that a script whose earlier
// statements return rows, or which fails after such a statement, does
// not leave a result set open: an open one keeps the SQLite connection
// busy, and closing the database then blocks forever.
func TestScriptReleasesIntermediateRows(t *testing.T) {
	t.Parallel()
	for _, query := range []string{
		"SELECT 1; SELECT 2",
		"SELECT 1; ASSERT FALSE AS 'stop'",
	} {
		t.Run(query, func(t *testing.T) {
			t.Parallel()
			db, err := sql.Open("googlesqlite", ":memory:")
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			conn, err := db.Conn(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if rows, err := conn.QueryContext(ctx, query); err == nil {
				for rows.Next() {
				}
				_ = rows.Close()
			}
			done := make(chan struct{})
			go func() {
				_ = conn.Close()
				_ = db.Close()
				close(done)
			}()
			select {
			case <-done:
			case <-time.After(30 * time.Second):
				t.Fatal("closing the database blocked")
			}
		})
	}
}

// TestScriptExpressionNestedAggregates checks the expressions the driver
// evaluates itself (ASSERT, IF conditions, DECLARE defaults and SET)
// when they hold an ARRAY_AGG(... ORDER BY ...) over a subquery whose
// own aggregate gets the same generated column name ($agg1). Such an
// expression ran as a standalone query but failed in a script with
// `near "AS": syntax error`, because its columns were matched by name
// alone.
func TestScriptExpressionNestedAggregates(t *testing.T) {
	t.Parallel()
	// Rows a (pos 1) and b (pos 2), plus c at MAX(pos) + 1 = 3, in pos
	// order.
	const sub = "(SELECT TO_JSON_STRING(ARRAY_AGG(STRUCT(name) ORDER BY pos)) " +
		"FROM (SELECT name, pos FROM sena_t UNION ALL SELECT 'c', MAX(pos) + 1 FROM sena_t))"
	const want = `[{"name":"a"},{"name":"b"},{"name":"c"}]`
	cases := []struct {
		name    string
		query   string
		want    string
		wantErr string
	}{
		{
			name:  "ASSERT that holds",
			query: "ASSERT " + sub + " = '" + want + "' AS 'differs'; SELECT 'ok'",
			want:  "ok",
		},
		{
			name:  "ASSERT comparing two subqueries",
			query: "ASSERT " + sub + " = " + sub + " AS 'differs'; SELECT 'ok'",
			want:  "ok",
		},
		{
			name:    "ASSERT that fails",
			query:   "ASSERT " + sub + " = '[]' AS 'differs'; SELECT 'not reached'",
			wantErr: "differs",
		},
		{
			name:  "IF condition",
			query: "DECLARE r STRING DEFAULT 'no'; IF " + sub + " = '" + want + "' THEN SET r = 'yes'; END IF; SELECT r",
			want:  "yes",
		},
		{
			name:  "DECLARE default",
			query: "DECLARE s STRING DEFAULT " + sub + "; SELECT s",
			want:  want,
		},
		{
			name:  "SET",
			query: "DECLARE s STRING; SET s = " + sub + "; SELECT s",
			want:  want,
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
			for _, q := range []string{
				"CREATE TABLE sena_t (name STRING, pos INT64)",
				"INSERT INTO sena_t (name, pos) VALUES ('a', 1), ('b', 2)",
			} {
				if _, err := conn.ExecContext(ctx, q); err != nil {
					t.Fatal(err)
				}
			}
			var got string
			err = conn.QueryRowContext(ctx, tc.query).Scan(&got)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("got error %v, want one containing %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}
