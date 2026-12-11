package server_test

import (
	"reflect"
	"strings"
	"testing"

	"cloud.google.com/go/bigquery"
)

// TestScriptControlFlow checks that the statements inside procedural-
// language blocks (IF, WHILE, LOOP, REPEAT, CASE, FOR ... IN) run, so a
// script sees what they did.
func TestScriptControlFlow(t *testing.T) {
	env := newDDLTestEnv(t)
	cases := []struct {
		name string
		// sql uses %v for a per-mode suffix: script variables can leak
		// between queries on the shared env, so every case declares its
		// own names.
		sql  string
		want [][]bigquery.Value
	}{
		{
			name: "if",
			sql:  "DECLARE if_x%v INT64 DEFAULT 0; IF TRUE THEN SET if_x%v = 3; END IF; SELECT if_x%v",
			want: [][]bigquery.Value{{int64(3)}},
		},
		{
			name: "if_elseif_else",
			sql:  "DECLARE ie_x%v INT64 DEFAULT 0; IF FALSE THEN SET ie_x%v = 1; ELSEIF FALSE THEN SET ie_x%v = 2; ELSE SET ie_x%v = 3; END IF; SELECT ie_x%v",
			want: [][]bigquery.Value{{int64(3)}},
		},
		{
			name: "while",
			sql:  "DECLARE w_x%v INT64 DEFAULT 0; WHILE w_x%v < 5 DO SET w_x%v = w_x%v + 1; END WHILE; SELECT w_x%v",
			want: [][]bigquery.Value{{int64(5)}},
		},
		{
			name: "loop_break",
			sql:  "DECLARE l_x%v INT64 DEFAULT 0; LOOP SET l_x%v = l_x%v + 1; IF l_x%v >= 4 THEN BREAK; END IF; END LOOP; SELECT l_x%v",
			want: [][]bigquery.Value{{int64(4)}},
		},
		{
			name: "repeat",
			sql:  "DECLARE r_x%v INT64 DEFAULT 0; REPEAT SET r_x%v = r_x%v + 2; UNTIL r_x%v >= 5 END REPEAT; SELECT r_x%v",
			want: [][]bigquery.Value{{int64(6)}},
		},
		{
			name: "case",
			sql:  "DECLARE c_x%v STRING DEFAULT ''; CASE 2 WHEN 1 THEN SET c_x%v = 'one'; WHEN 2 THEN SET c_x%v = 'two'; END CASE; SELECT c_x%v",
			want: [][]bigquery.Value{{"two"}},
		},
		{
			name: "for_in",
			sql:  "DECLARE f_s%v INT64 DEFAULT 0; FOR f_r%v IN (SELECT n FROM UNNEST([1, 2, 3]) AS n) DO SET f_s%v = f_s%v + f_r%v.n; END FOR; SELECT f_s%v",
			want: [][]bigquery.Value{{int64(6)}},
		},
	}
	for _, mode := range ddlModes {
		suffix := strings.NewReplacer(".", "_").Replace(mode)
		for _, tc := range cases {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				sql := strings.ReplaceAll(tc.sql, "%v", "_"+suffix)
				rows, err := env.readParamQuery(mode, sql, nil)
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(rows, tc.want) {
					t.Fatalf("got rows %v, want %v", rows, tc.want)
				}
			})
		}
	}
}

// TestScriptRowCountAssert checks @@row_count and ASSERT through the
// BigQuery API: @@row_count is the number of rows the previous DML
// statement of the script changed, and a FALSE assertion fails the job
// with its description.
func TestScriptRowCountAssert(t *testing.T) {
	env := newDDLTestEnv(t)
	const msg = "publication state must contain exactly one guard row"
	for _, mode := range ddlModes {
		suffix := strings.NewReplacer(".", "_").Replace(mode)
		table := "dataset1.rc_pub_" + suffix
		env.mustExec(t, mode, "CREATE TABLE "+table+" (id INT64, state STRING)")
		env.mustExec(t, mode, "INSERT INTO "+table+" (id, state) VALUES (1, 'guard'), (2, 'other')")
		t.Run(mode+"/row_count", func(t *testing.T) {
			rows, err := env.readParamQuery(mode, "UPDATE "+table+" SET state = 'x' WHERE TRUE; SELECT @@row_count", nil)
			if err != nil {
				t.Fatal(err)
			}
			if want := [][]bigquery.Value{{int64(2)}}; !reflect.DeepEqual(rows, want) {
				t.Fatalf("got rows %v, want %v", rows, want)
			}
		})
		t.Run(mode+"/assert_holds", func(t *testing.T) {
			rows, err := env.readParamQuery(mode,
				"UPDATE "+table+" SET state = 'published' WHERE id = 1; "+
					"ASSERT @@row_count = 1 AS '"+msg+"'; "+
					"SELECT state FROM "+table+" WHERE id = 1", nil)
			if err != nil {
				t.Fatal(err)
			}
			if want := [][]bigquery.Value{{"published"}}; !reflect.DeepEqual(rows, want) {
				t.Fatalf("got rows %v, want %v", rows, want)
			}
		})
		t.Run(mode+"/assert_fails", func(t *testing.T) {
			_, err := env.readParamQuery(mode,
				"UPDATE "+table+" SET state = 'published' WHERE id = 99; "+
					"ASSERT @@row_count = 1 AS '"+msg+"'; "+
					"SELECT 'not reached'", nil)
			if err == nil || !strings.Contains(err.Error(), msg) {
				t.Fatalf("got error %v, want one containing %q", err, msg)
			}
		})
	}
}

// TestScriptAssertInformationSchema runs a guard script that creates a
// partitioned, clustered table from a source table and then asserts its
// schema, partitioning and clustering through INFORMATION_SCHEMA.COLUMNS.
// The first assertion compares ARRAY_AGG(... ORDER BY ...) over a UNION
// ALL whose branch has its own MAX(...); it failed with
// `ASSERT: near "AS": syntax error`. The script runs twice: the second
// time CREATE TABLE IF NOT EXISTS leaves the table alone.
func TestScriptAssertInformationSchema(t *testing.T) {
	env := newDDLTestEnv(t)
	const columns = "`test.dataset1.INFORMATION_SCHEMA.COLUMNS`"
	script := func(target, clustering string) string {
		return "CREATE TABLE IF NOT EXISTS `test.dataset1." + target + "`\n" +
			"PARTITION BY DATE_TRUNC(run_month_date, MONTH)\n" +
			"CLUSTER BY externalAlertId, legalEntity, country\n" +
			"AS SELECT *, CAST(NULL AS DATE) AS run_month_date\n" +
			"FROM `test.dataset1.ai_src` WHERE FALSE;\n" +
			"ASSERT (\n" +
			"  SELECT TO_JSON_STRING(ARRAY_AGG(STRUCT(column_name, data_type, is_nullable) ORDER BY ordinal_position))\n" +
			"  FROM (\n" +
			"    SELECT column_name, data_type, is_nullable, ordinal_position\n" +
			"    FROM " + columns + " WHERE table_name = 'ai_src'\n" +
			"    UNION ALL\n" +
			"    SELECT 'run_month_date', 'DATE', 'YES', MAX(ordinal_position) + 1\n" +
			"    FROM " + columns + " WHERE table_name = 'ai_src'\n" +
			"  )\n" +
			") = (\n" +
			"  SELECT TO_JSON_STRING(ARRAY_AGG(STRUCT(column_name, data_type, is_nullable) ORDER BY ordinal_position))\n" +
			"  FROM " + columns + " WHERE table_name = '" + target + "'\n" +
			") AS 'Shared output schema differs from the scenario output';\n" +
			"ASSERT (\n" +
			"  SELECT COUNT(*) = 1 FROM " + columns + "\n" +
			"  WHERE table_name = '" + target + "'\n" +
			"    AND column_name = 'run_month_date' AND is_partitioning_column = 'YES'\n" +
			") AS 'Shared output must be partitioned by run_month_date';\n" +
			"ASSERT (\n" +
			"  SELECT STRING_AGG(column_name, ',' ORDER BY clustering_ordinal_position)\n" +
			"  FROM " + columns + "\n" +
			"  WHERE table_name = '" + target + "' AND clustering_ordinal_position IS NOT NULL\n" +
			") = '" + clustering + "'\n" +
			"AS 'Shared output clustering differs';\n" +
			"SELECT 'ok'"
	}
	for _, mode := range ddlModes {
		suffix := strings.NewReplacer(".", "_").Replace(mode)
		target := "ai_hist_" + suffix
		env.mustExec(t, mode, "CREATE OR REPLACE TABLE dataset1.ai_src (externalAlertId STRING, legalEntity STRING, country STRING, amount NUMERIC)")
		for _, run := range []string{"create", "existing"} {
			t.Run(mode+"/"+run, func(t *testing.T) {
				rows, err := env.readParamQuery(mode, script(target, "externalAlertId,legalEntity,country"), nil)
				if err != nil {
					t.Fatal(err)
				}
				if want := [][]bigquery.Value{{"ok"}}; !reflect.DeepEqual(rows, want) {
					t.Fatalf("got rows %v, want %v", rows, want)
				}
			})
		}
		t.Run(mode+"/clustering_differs", func(t *testing.T) {
			const msg = "Shared output clustering differs"
			_, err := env.readParamQuery(mode, script(target, "country"), nil)
			if err == nil || !strings.Contains(err.Error(), msg) {
				t.Fatalf("got error %v, want one containing %q", err, msg)
			}
		})
	}
}
