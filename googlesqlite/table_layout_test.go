package googlesqlite_test

import (
	"database/sql"
	"reflect"
	"testing"
)

// TestTableLayoutInformationSchema checks that every accepted form of
// PARTITION BY still creates a working table, and that
// INFORMATION_SCHEMA.COLUMNS reports the partitioning column
// (is_partitioning_column) and the clustering columns
// (clustering_ordinal_position) of each.
func TestTableLayoutInformationSchema(t *testing.T) {
	db, err := sql.Open("googlesqlite", ":memory:?_test=table_layout")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	type col struct {
		Name         string
		Partitioning string
		Clustering   any
	}
	for _, c := range []struct {
		table, ddl string
		want       []col
	}{
		{"p_col", "CREATE TABLE ds.p_col (dt DATE, a INT64) PARTITION BY dt",
			[]col{{"dt", "YES", nil}, {"a", "NO", nil}}},
		{"p_date", "CREATE TABLE ds.p_date (ts TIMESTAMP, a INT64) PARTITION BY DATE(ts)",
			[]col{{"ts", "YES", nil}, {"a", "NO", nil}}},
		{"p_ts_trunc", "CREATE TABLE ds.p_ts_trunc (ts TIMESTAMP, a INT64) PARTITION BY TIMESTAMP_TRUNC(ts, HOUR)",
			[]col{{"ts", "YES", nil}, {"a", "NO", nil}}},
		{"p_date_trunc", "CREATE TABLE ds.p_date_trunc (dt DATE, a INT64) PARTITION BY DATE_TRUNC(dt, MONTH)",
			[]col{{"dt", "YES", nil}, {"a", "NO", nil}}},
		{"p_dt_trunc", "CREATE TABLE ds.p_dt_trunc (d DATETIME, a INT64) PARTITION BY DATETIME_TRUNC(d, DAY)",
			[]col{{"d", "YES", nil}, {"a", "NO", nil}}},
		{"p_range", "CREATE TABLE ds.p_range (a INT64, id INT64) PARTITION BY RANGE_BUCKET(id, GENERATE_ARRAY(0, 100, 10))",
			[]col{{"a", "NO", nil}, {"id", "YES", nil}}},
		{"p_ingest_date", "CREATE TABLE ds.p_ingest_date (a INT64) PARTITION BY _PARTITIONDATE",
			[]col{{"a", "NO", nil}}},
		{"p_ingest_time", "CREATE TABLE ds.p_ingest_time (a INT64) PARTITION BY DATE(_PARTITIONTIME) CLUSTER BY a",
			[]col{{"a", "NO", int64(1)}}},
		{"p_quoted", "CREATE OR REPLACE TABLE ds.p_quoted (`my col` DATE, a INT64) PARTITION BY `my col` CLUSTER BY a OPTIONS(description='x')",
			[]col{{"my col", "YES", nil}, {"a", "NO", int64(1)}}},
		{"p_alerts", "CREATE TABLE IF NOT EXISTS ds.p_alerts (dt DATE, external_alert_id STRING, legal_entity STRING, country STRING) PARTITION BY dt CLUSTER BY external_alert_id, legal_entity, country",
			[]col{{"dt", "YES", nil}, {"external_alert_id", "NO", int64(1)}, {"legal_entity", "NO", int64(2)}, {"country", "NO", int64(3)}}},
		{"p_ctas", "CREATE TABLE ds.p_ctas PARTITION BY dt CLUSTER BY a AS SELECT DATE '2024-01-01' AS dt, 1 AS a",
			[]col{{"dt", "YES", nil}, {"a", "NO", int64(1)}}},
		{"p_lower", "create table ds.p_lower (dt date, a int64) partition by dt",
			[]col{{"dt", "YES", nil}, {"a", "NO", nil}}},
		{"p_none", "CREATE TABLE ds.p_none (a INT64, b STRING)",
			[]col{{"a", "NO", nil}, {"b", "NO", nil}}},
	} {
		t.Run(c.table, func(t *testing.T) {
			if _, err := db.Exec(c.ddl); err != nil {
				t.Fatal(err)
			}
			rows, err := db.Query("SELECT column_name, is_partitioning_column, clustering_ordinal_position FROM ds.INFORMATION_SCHEMA.COLUMNS WHERE table_name = '" + c.table + "' ORDER BY ordinal_position")
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			var got []col
			for rows.Next() {
				var name, partitioning string
				var clustering sql.NullInt64
				if err := rows.Scan(&name, &partitioning, &clustering); err != nil {
					t.Fatal(err)
				}
				r := col{Name: name, Partitioning: partitioning}
				if clustering.Valid {
					r.Clustering = clustering.Int64
				}
				got = append(got, r)
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Fatalf("got %v, want %v", got, c.want)
			}
		})
	}

	// The tables still behave as before: rows, DEFAULT and NOT NULL,
	// CTAS data, CREATE TEMP TABLE and window PARTITION BY in a script.
	for _, q := range []string{
		"CREATE TABLE ds.p_dml (dt DATE NOT NULL, a INT64 DEFAULT 5) PARTITION BY dt OPTIONS(require_partition_filter=true)",
		"INSERT INTO ds.p_dml (dt) VALUES (DATE '2024-01-01'), (DATE '2024-01-02')",
		"CREATE TEMP TABLE p_temp (dt DATE, a INT64) PARTITION BY dt",
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if _, err := db.Exec("INSERT INTO ds.p_dml (a) VALUES (1)"); err == nil {
		t.Error("NOT NULL of a partitioned table is not enforced")
	}
	var sum, n int64
	if err := db.QueryRow("SELECT SUM(a), COUNT(*) FROM ds.p_dml WHERE dt >= DATE '2024-01-01'").Scan(&sum, &n); err != nil || sum != 10 || n != 2 {
		t.Errorf("p_dml: sum=%d n=%d err=%v", sum, n, err)
	}
	if err := db.QueryRow("SELECT a FROM ds.p_ctas").Scan(&n); err != nil || n != 1 {
		t.Errorf("p_ctas: %d %v", n, err)
	}
	if err := db.QueryRow("CREATE TABLE ds.p_script (dt DATE, a INT64) PARTITION BY dt; INSERT INTO ds.p_script VALUES (DATE '2024-01-01', 7), (DATE '2024-01-01', 8); SELECT MAX(r) FROM (SELECT ROW_NUMBER() OVER (PARTITION BY dt ORDER BY a) AS r FROM ds.p_script)").Scan(&n); err != nil || n != 2 {
		t.Errorf("script: %d %v", n, err)
	}
}

// TestTableLayoutSurvivesReopen checks that the partitioning and
// clustering columns are stored with the table spec, so a file-backed
// database reports them after it is reopened.
func TestTableLayoutSurvivesReopen(t *testing.T) {
	dsn := "file:" + t.TempDir() + "/layout.db"
	db, err := sql.Open("googlesqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE ds.t (dt DATE, a STRING, b STRING) PARTITION BY dt CLUSTER BY b, a"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db, err = sql.Open("googlesqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query("SELECT column_name, is_partitioning_column, IFNULL(clustering_ordinal_position, 0) FROM ds.INFORMATION_SCHEMA.COLUMNS WHERE table_name = 't' ORDER BY ordinal_position")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got [][]any
	for rows.Next() {
		var name, partitioning string
		var clustering int64
		if err := rows.Scan(&name, &partitioning, &clustering); err != nil {
			t.Fatal(err)
		}
		got = append(got, []any{name, partitioning, clustering})
	}
	want := [][]any{{"dt", "YES", int64(0)}, {"a", "NO", int64(2)}, {"b", "NO", int64(1)}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("after reopen: got %v, want %v", got, want)
	}
}
