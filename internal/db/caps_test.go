package db

import (
	"strings"
	"testing"
)

func TestParseVersion(t *testing.T) {
	cases := []struct {
		raw                 string
		major, minor, patch int
		maria               bool
	}{
		{"5.7.44-log", 5, 7, 44, false},
		{"5.7.44", 5, 7, 44, false},
		{"8.0.36", 8, 0, 36, false},
		{"8.0.22-13", 8, 0, 22, false},
		{"8.4.3", 8, 4, 3, false},
		{"8.4.3-commercial", 8, 4, 3, false},
		{"10.11.6-MariaDB-1:10.11.6+maria~ubu2204", 10, 11, 6, true},
	}
	for _, c := range cases {
		v, err := ParseVersion(c.raw)
		if err != nil {
			t.Errorf("ParseVersion(%q) error: %v", c.raw, err)
			continue
		}
		if v.Major != c.major || v.Minor != c.minor || v.Patch != c.patch || v.MariaDB != c.maria {
			t.Errorf("ParseVersion(%q) = %+v", c.raw, v)
		}
		if v.Raw != c.raw {
			t.Errorf("ParseVersion(%q).Raw = %q", c.raw, v.Raw)
		}
	}
}

func TestParseVersionInvalid(t *testing.T) {
	for _, raw := range []string{"", "abc", "8", "8.x.1"} {
		if _, err := ParseVersion(raw); err == nil {
			t.Errorf("ParseVersion(%q) expected an error", raw)
		}
	}
}

func TestVersionAtLeast(t *testing.T) {
	v := Version{Major: 8, Minor: 0, Patch: 22}
	if !v.AtLeast(8, 0, 22) || !v.AtLeast(5, 7, 99) || !v.AtLeast(8, 0, 0) {
		t.Error("AtLeast should be true for equal or older versions")
	}
	if v.AtLeast(8, 0, 23) || v.AtLeast(8, 4, 0) || v.AtLeast(9, 0, 0) {
		t.Error("AtLeast should be false for newer versions")
	}
}

func TestCapsFor(t *testing.T) {
	cases := []struct {
		raw        string
		perfSchema bool
		want       Caps
	}{
		{"5.7.44-log", true, Caps{QueryCache: true, ReplicaSyntax: false, ThreadSource: SourcePSThreads}},
		{"5.7.44-log", false, Caps{QueryCache: true, ReplicaSyntax: false, ThreadSource: SourceShowProcesslist}},
		{"8.0.21", true, Caps{QueryCache: false, ReplicaSyntax: false, ThreadSource: SourcePSThreads}},
		{"8.0.22", true, Caps{QueryCache: false, ReplicaSyntax: true, ThreadSource: SourcePSProcesslist}},
		{"8.0.36", false, Caps{QueryCache: false, ReplicaSyntax: true, ThreadSource: SourceShowProcesslist}},
		{"8.4.3", true, Caps{QueryCache: false, ReplicaSyntax: true, ThreadSource: SourcePSProcesslist}},
		{"10.11.6-MariaDB", true, Caps{QueryCache: true, ReplicaSyntax: false, ThreadSource: SourceShowProcesslist}},
	}
	for _, c := range cases {
		v, err := ParseVersion(c.raw)
		if err != nil {
			t.Fatalf("ParseVersion(%q): %v", c.raw, err)
		}
		if got := CapsFor(v, c.perfSchema); got != c.want {
			t.Errorf("CapsFor(%q, %v) = %+v, want %+v", c.raw, c.perfSchema, got, c.want)
		}
	}
}

func TestThreadsQuery(t *testing.T) {
	q := threadsQuery(SourcePSThreads, 200)
	if !strings.Contains(q, "performance_schema.threads") || !strings.Contains(q, "LEFT(PROCESSLIST_INFO, 200)") {
		t.Errorf("unexpected threads query: %s", q)
	}
	q = threadsQuery(SourcePSProcesslist, 200)
	if !strings.Contains(q, "performance_schema.processlist") || !strings.Contains(q, "LEFT(INFO, 200)") {
		t.Errorf("unexpected processlist query: %s", q)
	}
	// mysqltop's own connection is left out by the server, at no extra cost.
	for _, src := range []ThreadSource{SourcePSThreads, SourcePSProcesslist} {
		if q := threadsQuery(src, 200); !strings.Contains(q, "<> CONNECTION_ID()") {
			t.Errorf("%v query does not exclude our own connection: %s", src, q)
		}
	}
	if q := threadsQuery(SourceShowProcesslist, 200); q != "SHOW PROCESSLIST" {
		t.Errorf("fallback query = %q", q)
	}
}

func TestStatusQuery(t *testing.T) {
	old := statusQuery(Caps{QueryCache: true}, false)
	if !strings.Contains(old, "'Qcache_hits'") {
		t.Error("query cache counters should be requested when the server has a query cache")
	}
	if strings.Contains(old, "LIKE") {
		t.Error("command counters should not be requested unless asked for")
	}
	modern := statusQuery(Caps{}, true)
	if strings.Contains(modern, "Qcache") {
		t.Error("query cache counters must not be requested on MySQL 8")
	}
	if !strings.Contains(modern, `LIKE 'Com\_%'`) {
		t.Errorf("command counters missing: %s", modern)
	}
	for _, name := range []string{"Questions", "Uptime", "Threads_running", "Slow_queries"} {
		if !strings.Contains(modern, "'"+name+"'") {
			t.Errorf("status query is missing %s", name)
		}
	}
}

func TestReplicaQuery(t *testing.T) {
	if q := replicaQuery(Caps{ReplicaSyntax: true}); q != "SHOW REPLICA STATUS" {
		t.Errorf("got %q", q)
	}
	if q := replicaQuery(Caps{}); q != "SHOW SLAVE STATUS" {
		t.Errorf("got %q", q)
	}
}

func TestParseReplicaStatus(t *testing.T) {
	legacy := parseReplicaStatus(map[string]string{
		"Slave_IO_Running":      "Yes",
		"Slave_SQL_Running":     "No",
		"Seconds_Behind_Master": "42",
		"Master_Host":           "db-primary",
		"Last_Error":            "duplicate key",
	})
	if legacy.IORunning != "Yes" || legacy.SQLRunning != "No" || !legacy.LagKnown || legacy.SecondsBehind != 42 ||
		legacy.SourceHost != "db-primary" || legacy.LastError != "duplicate key" {
		t.Errorf("legacy columns parsed as %+v", legacy)
	}
	modern := parseReplicaStatus(map[string]string{
		"Replica_IO_Running":  "Yes",
		"Replica_SQL_Running": "Yes",
		"Source_Host":         "db-primary",
		// Seconds_Behind_Source is NULL, so it is absent from the map.
	})
	if modern.IORunning != "Yes" || modern.SQLRunning != "Yes" || modern.LagKnown || modern.SourceHost != "db-primary" {
		t.Errorf("modern columns parsed as %+v", modern)
	}
}

func TestExplainable(t *testing.T) {
	yes := []string{
		"SELECT 1",
		"  select * from t",
		"/* app:web */ SELECT 1",
		"INSERT INTO t VALUES (1)",
		"update t set a = 1",
		"DELETE FROM t",
		"REPLACE INTO t VALUES (1)",
		"WITH x AS (SELECT 1) SELECT * FROM x",
	}
	no := []string{
		"",
		"ANALYZE SELECT 1",
		"ANALYZE TABLE t",
		"FORMAT=JSON SELECT 1",
		"DROP TABLE t",
		"SHOW PROCESSLIST",
		"/* unterminated SELECT 1",
		"SELECTED",
	}
	for _, q := range yes {
		if !Explainable(q) {
			t.Errorf("Explainable(%q) = false, want true", q)
		}
	}
	for _, q := range no {
		if Explainable(q) {
			t.Errorf("Explainable(%q) = true, want false", q)
		}
	}
}

func TestExplainGuard(t *testing.T) {
	version := func(raw string) Version {
		v, err := ParseVersion(raw)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	cases := []struct {
		server, query string
		readOnly      bool
		refused       bool
	}{
		// Reads are explained inside a read-only transaction everywhere.
		{"5.7.44-log", "SELECT 1", true, false},
		{"5.7.44-log", "/* app */ with x as (select 1) select * from x", true, false},
		{"8.0.36", "SELECT 1", true, false},
		{"8.4.3", "WITH x AS (SELECT 1) SELECT * FROM x", true, false},
		// A read-only transaction refuses EXPLAIN of a statement that writes.
		// Before 8.0 EXPLAIN can run code the statement calls, so without
		// that guard such statements are not explained at all.
		{"5.7.44-log", "UPDATE t SET a = 1", false, true},
		{"5.7.44-log", "delete from t", false, true},
		{"5.7.44-log", "INSERT INTO t VALUES (1)", false, true},
		{"5.7.44-log", "REPLACE INTO t VALUES (1)", false, true},
		{"10.11.6-MariaDB", "UPDATE t SET a = 1", false, true},
		// From 8.0 they are explained in a transaction that is rolled back.
		{"8.0.36", "UPDATE t SET a = 1", false, false},
		{"8.0.36", "delete from t", false, false},
		{"8.4.3", "INSERT INTO t VALUES (1)", false, false},
		{"8.4.3", "REPLACE INTO t VALUES (1)", false, false},
		// Anything else is never explained.
		{"8.4.3", "DROP TABLE t", false, true},
		{"5.7.44-log", "ANALYZE SELECT 1", false, true},
		{"8.0.36", "", false, true},
	}
	for _, c := range cases {
		readOnly, err := explainGuard(version(c.server), c.query)
		if (err != nil) != c.refused {
			t.Errorf("explainGuard(%s, %q): error %v, want refused=%v", c.server, c.query, err, c.refused)
			continue
		}
		if err == nil && readOnly != c.readOnly {
			t.Errorf("explainGuard(%s, %q): readOnly %v, want %v", c.server, c.query, readOnly, c.readOnly)
		}
	}
}
