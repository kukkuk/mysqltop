// Package db talks to MySQL. It keeps the load on the server as low as it can:
// one connection, no prepared statements, and only the counters a view needs.
package db

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Version is a parsed MySQL server version.
type Version struct {
	Major, Minor, Patch int
	MariaDB             bool
	Raw                 string
}

// ParseVersion parses strings such as "5.7.44-log" or "8.4.3".
func ParseVersion(raw string) (Version, error) {
	v := Version{Raw: raw, MariaDB: strings.Contains(strings.ToLower(raw), "mariadb")}
	numeric := raw
	if i := strings.IndexAny(raw, "-+ "); i >= 0 {
		numeric = raw[:i]
	}
	parts := strings.Split(numeric, ".")
	if len(parts) < 3 {
		return Version{}, fmt.Errorf("unrecognised server version %q", raw)
	}
	nums := make([]int, 3)
	for i := 0; i < 3; i++ {
		n, err := strconv.Atoi(parts[i])
		if err != nil {
			return Version{}, fmt.Errorf("unrecognised server version %q", raw)
		}
		nums[i] = n
	}
	v.Major, v.Minor, v.Patch = nums[0], nums[1], nums[2]
	return v, nil
}

// AtLeast reports whether v is the given version or newer.
func (v Version) AtLeast(major, minor, patch int) bool {
	if v.Major != major {
		return v.Major > major
	}
	if v.Minor != minor {
		return v.Minor > minor
	}
	return v.Patch >= patch
}

func (v Version) String() string {
	return fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Patch)
}

// ThreadSource is where the thread list is read from.
type ThreadSource int

const (
	// SourceShowProcesslist uses SHOW PROCESSLIST. It works everywhere but
	// holds a global mutex while the server walks its threads.
	SourceShowProcesslist ThreadSource = iota
	// SourcePSThreads reads performance_schema.threads, which takes no mutex.
	SourcePSThreads
	// SourcePSProcesslist reads performance_schema.processlist (8.0.22+),
	// which takes no mutex.
	SourcePSProcesslist
)

func (s ThreadSource) String() string {
	switch s {
	case SourcePSThreads:
		return "performance_schema.threads"
	case SourcePSProcesslist:
		return "performance_schema.processlist"
	default:
		return "SHOW PROCESSLIST"
	}
}

// Caps describes what a server version supports.
type Caps struct {
	QueryCache    bool // query cache counters exist (removed in 8.0)
	ReplicaSyntax bool // SHOW REPLICA STATUS (8.0.22+; the only form in 8.4)
	ThreadSource  ThreadSource
}

// CapsFor picks the behaviour for a server version. perfSchema says whether
// performance_schema is enabled on the server.
func CapsFor(v Version, perfSchema bool) Caps {
	if v.MariaDB {
		return Caps{QueryCache: true, ThreadSource: SourceShowProcesslist}
	}
	c := Caps{
		QueryCache:    !v.AtLeast(8, 0, 0),
		ReplicaSyntax: v.AtLeast(8, 0, 22),
		ThreadSource:  SourceShowProcesslist,
	}
	if perfSchema {
		if v.AtLeast(8, 0, 22) {
			c.ThreadSource = SourcePSProcesslist
		} else {
			c.ThreadSource = SourcePSThreads
		}
	}
	return c
}

// threadsQuery returns the thread list query. Every form yields the columns
// id, user, host, db, command, time, state and info (matched by name). The
// performance_schema forms leave out our own connection; SHOW PROCESSLIST
// cannot, so Threads removes that row afterwards.
func threadsQuery(src ThreadSource, infoLen int) string {
	switch src {
	case SourcePSThreads:
		return fmt.Sprintf("SELECT PROCESSLIST_ID AS id, PROCESSLIST_USER AS user, PROCESSLIST_HOST AS host, "+
			"PROCESSLIST_DB AS db, PROCESSLIST_COMMAND AS command, PROCESSLIST_TIME AS time, "+
			"PROCESSLIST_STATE AS state, LEFT(PROCESSLIST_INFO, %d) AS info "+
			"FROM performance_schema.threads WHERE PROCESSLIST_ID IS NOT NULL "+
			"AND PROCESSLIST_ID <> CONNECTION_ID()", infoLen)
	case SourcePSProcesslist:
		return fmt.Sprintf("SELECT ID AS id, USER AS user, HOST AS host, DB AS db, COMMAND AS command, "+
			"TIME AS time, STATE AS state, LEFT(INFO, %d) AS info FROM performance_schema.processlist "+
			"WHERE ID <> CONNECTION_ID()", infoLen)
	default:
		return "SHOW PROCESSLIST"
	}
}

// headerCounters are the status counters the header needs on every refresh.
var headerCounters = []string{
	"Uptime", "Questions", "Slow_queries",
	"Threads_connected", "Threads_running", "Threads_cached",
	"Com_select", "Com_insert", "Com_update", "Com_delete",
	"Key_reads", "Key_read_requests",
	"Innodb_buffer_pool_reads", "Innodb_buffer_pool_read_requests",
	"Bytes_received", "Bytes_sent",
}

var queryCacheCounters = []string{"Qcache_hits"}

// statusQuery asks only for the counters that will be displayed.
func statusQuery(c Caps, withCommands bool) string {
	names := append([]string{}, headerCounters...)
	if c.QueryCache {
		names = append(names, queryCacheCounters...)
	}
	q := "SHOW GLOBAL STATUS WHERE Variable_name IN ('" + strings.Join(names, "','") + "')"
	if withCommands {
		q += ` OR Variable_name LIKE 'Com\_%'`
	}
	return q
}

func replicaQuery(c Caps) string {
	if c.ReplicaSyntax {
		return "SHOW REPLICA STATUS"
	}
	return "SHOW SLAVE STATUS"
}

// ReplicaStatus is the part of the replication status shown in the header.
type ReplicaStatus struct {
	IORunning     string
	SQLRunning    string
	SecondsBehind int64
	LagKnown      bool // false when the server reports NULL lag
	SourceHost    string
	LastError     string
}

// parseReplicaStatus reads either the legacy (Slave/Master) or the current
// (Replica/Source) column names. NULL columns are absent from the map.
func parseReplicaStatus(row map[string]string) ReplicaStatus {
	pick := func(names ...string) (string, bool) {
		for _, n := range names {
			if v, ok := row[n]; ok {
				return v, true
			}
		}
		return "", false
	}
	var r ReplicaStatus
	r.IORunning, _ = pick("Replica_IO_Running", "Slave_IO_Running")
	r.SQLRunning, _ = pick("Replica_SQL_Running", "Slave_SQL_Running")
	r.SourceHost, _ = pick("Source_Host", "Master_Host")
	r.LastError, _ = pick("Last_Error")
	if lag, ok := pick("Seconds_Behind_Source", "Seconds_Behind_Master"); ok {
		if n, err := strconv.ParseInt(lag, 10, 64); err == nil {
			r.SecondsBehind, r.LagKnown = n, true
		}
	}
	return r
}

var explainableKeywords = map[string]bool{
	"SELECT": true, "INSERT": true, "UPDATE": true, "DELETE": true, "REPLACE": true, "WITH": true,
}

// statementKeyword returns the first word of a statement in upper case,
// skipping leading comments, or "" if there is none.
func statementKeyword(query string) string {
	q := strings.TrimSpace(query)
	for strings.HasPrefix(q, "/*") {
		end := strings.Index(q, "*/")
		if end < 0 {
			return ""
		}
		q = strings.TrimSpace(q[end+2:])
	}
	end := 0
	for end < len(q) && (q[end] >= 'a' && q[end] <= 'z' || q[end] >= 'A' && q[end] <= 'Z') {
		end++
	}
	return strings.ToUpper(q[:end])
}

// Explainable reports whether it is safe to prefix a statement with EXPLAIN.
// Only plain data statements qualify: anything else could make EXPLAIN do
// real work (for example "ANALYZE SELECT ..." would execute the query).
func Explainable(query string) bool {
	return explainableKeywords[statementKeyword(query)]
}

var (
	errNotExplainable = errors.New("only SELECT, INSERT, UPDATE, DELETE, REPLACE and WITH statements can be explained")
	errUnguardedWrite = errors.New("statements that change data are not explained on servers older than MySQL 8.0: " +
		"EXPLAIN there can run code the statement calls, with your rights, and the server offers no way to prevent it")
)

// explainGuard decides how a statement taken from another session may be
// explained, or refuses it.
//
// The statement runs with this account's rights, and EXPLAIN is not always
// passive: before MySQL 8.0 it runs stored functions the statement calls
// while planning. The guard is a read-only transaction, in which the server
// refuses every change to table data. That works for reads. For a statement
// that writes, the server refuses EXPLAIN itself in a read-only transaction,
// so before 8.0 such statements are not explained at all; from 8.0, where
// EXPLAIN no longer runs that code, they are explained in an ordinary
// transaction that is rolled back.
func explainGuard(v Version, query string) (readOnly bool, err error) {
	switch keyword := statementKeyword(query); {
	case !explainableKeywords[keyword]:
		return false, errNotExplainable
	case keyword == "SELECT" || keyword == "WITH":
		return true, nil
	case v.MariaDB || !v.AtLeast(8, 0, 0):
		return false, errUnguardedWrite
	}
	return false, nil
}
