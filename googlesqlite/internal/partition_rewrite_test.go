package internal

import "testing"

func TestStripPartitionByClause(t *testing.T) {
	for _, c := range []struct {
		name, in, want string
	}{
		// CREATE TABLE keeps the partitioning column.
		{"column", "CREATE TABLE ds.t (dt DATE) PARTITION BY dt", "CREATE TABLE ds.t (dt DATE) PARTITION BY dt "},
		{"date", "CREATE TABLE ds.t (ts TIMESTAMP) PARTITION BY DATE(ts) CLUSTER BY a", "CREATE TABLE ds.t (ts TIMESTAMP) PARTITION BY ts CLUSTER BY a"},
		{"timestamp_trunc", "CREATE TABLE ds.t (ts TIMESTAMP) PARTITION BY TIMESTAMP_TRUNC(ts, DAY) OPTIONS(x=1)", "CREATE TABLE ds.t (ts TIMESTAMP) PARTITION BY ts OPTIONS(x=1)"},
		{"date_trunc", "CREATE TABLE ds.t (dt DATE) PARTITION BY DATE_TRUNC(dt, MONTH)", "CREATE TABLE ds.t (dt DATE) PARTITION BY dt "},
		{"range_bucket", "CREATE TABLE ds.t (id INT64) PARTITION BY RANGE_BUCKET(id, GENERATE_ARRAY(0, 100, 10))", "CREATE TABLE ds.t (id INT64) PARTITION BY id "},
		{"backtick", "CREATE TABLE ds.t (`my col` DATE) PARTITION BY `my col`", "CREATE TABLE ds.t (`my col` DATE) PARTITION BY `my col` "},
		{"or_replace_lower", "create or replace table ds.t (dt date) partition by dt", "create or replace table ds.t (dt date) PARTITION BY dt "},
		{"ctas", "CREATE TABLE ds.t PARTITION BY dt AS SELECT CURRENT_DATE() AS dt", "CREATE TABLE ds.t PARTITION BY dt AS SELECT CURRENT_DATE() AS dt"},
		{"second_statement", "SELECT 1; CREATE TABLE ds.t (dt DATE) PARTITION BY dt", "SELECT 1; CREATE TABLE ds.t (dt DATE) PARTITION BY dt "},

		// Removed as before: ingestion-time partitioning, other
		// statements and CREATE TEMP TABLE.
		{"partitiondate", "CREATE TABLE ds.t (a INT64) PARTITION BY _PARTITIONDATE", "CREATE TABLE ds.t (a INT64) "},
		{"partitiontime", "CREATE TABLE ds.t (a INT64) PARTITION BY DATE(_PARTITIONTIME) CLUSTER BY a", "CREATE TABLE ds.t (a INT64) CLUSTER BY a"},
		{"timestamp_trunc_partitiontime", "CREATE TABLE ds.t (a INT64) PARTITION BY TIMESTAMP_TRUNC(_PARTITIONTIME, HOUR)", "CREATE TABLE ds.t (a INT64) "},
		{"temp_table", "CREATE TEMP TABLE t (dt DATE) PARTITION BY dt", "CREATE TEMP TABLE t (dt DATE) "},
		{"materialized_view", "CREATE MATERIALIZED VIEW ds.v PARTITION BY dt AS SELECT dt FROM ds.t", "CREATE MATERIALIZED VIEW ds.v AS SELECT dt FROM ds.t"},
		{"select_after_create", "CREATE TABLE ds.t (dt DATE); CREATE MATERIALIZED VIEW ds.v PARTITION BY dt AS SELECT dt FROM ds.t", "CREATE TABLE ds.t (dt DATE); CREATE MATERIALIZED VIEW ds.v AS SELECT dt FROM ds.t"},

		// Left alone: PARTITION BY inside parentheses and string literals.
		{"window", "SELECT ROW_NUMBER() OVER (PARTITION BY a ORDER BY b) FROM t", "SELECT ROW_NUMBER() OVER (PARTITION BY a ORDER BY b) FROM t"},
		{"string", "SELECT 'PARTITION BY dt' AS s", "SELECT 'PARTITION BY dt' AS s"},
		{"semicolon_in_string", "SELECT ';' AS s; SELECT 1", "SELECT ';' AS s; SELECT 1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := stripPartitionByClause(c.in); got != c.want {
				t.Errorf("stripPartitionByClause(%q)\n got %q\nwant %q", c.in, got, c.want)
			}
		})
	}
}

func TestPartitionExprColumn(t *testing.T) {
	for in, want := range map[string]string{
		" dt ":                        "dt",
		" DATE(ts) ":                  "ts",
		" DATE ( ts ) ":               "ts",
		" TIMESTAMP_TRUNC(ts, HOUR) ": "ts",
		" DATETIME_TRUNC(d, DAY) ":    "d",
		" DATE_TRUNC(dt, YEAR) ":      "dt",
		" RANGE_BUCKET(id, GENERATE_ARRAY(0, 9, 1)) ": "id",
		" `a b` ":                "`a b`",
		" _PARTITIONDATE ":       "",
		" DATE(_PARTITIONTIME) ": "",
		" `_PARTITIONTIME` ":     "",
		" DATE('2024-01-01') ":   "",
		" 1 ":                    "",
		"":                       "",
	} {
		if got := partitionExprColumn(in); got != want {
			t.Errorf("partitionExprColumn(%q) = %q, want %q", in, got, want)
		}
	}
}
