package db

import (
	"context"
	"crypto/tls"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-sql-driver/mysql"

	"mysqltop/internal/proc"
	"mysqltop/internal/stats"
)

// infoLen is how much statement text the thread list fetches per thread. The
// full text is only read on demand, for one thread at a time.
const infoLen = 200

// Options are the connection settings.
type Options struct {
	User     string
	Password string
	Host     string
	Port     int
	Socket   string
	Database string
	TLS      string
}

// Table is a generic result set, used for EXPLAIN output.
type Table struct {
	Columns []string
	Rows    [][]string
}

type replicaState int

const (
	replicaUnknown replicaState = iota
	replicaYes
	replicaNo
)

// Client is a single-connection MySQL monitor client.
type Client struct {
	db       *sql.DB
	version  Version
	hostname string

	mu      sync.Mutex
	caps    Caps
	replica replicaState
}

// legacySuites are RSA key exchange suites. MySQL 5.7 offers nothing else
// that Go supports, and Go stopped enabling them by default, so without them
// the TLS handshake with a 5.7 server fails. Go still prefers the modern
// suites whenever the server has them.
var legacySuites = []uint16{
	tls.TLS_RSA_WITH_AES_128_GCM_SHA256,
	tls.TLS_RSA_WITH_AES_256_GCM_SHA384,
	tls.TLS_RSA_WITH_AES_128_CBC_SHA,
	tls.TLS_RSA_WITH_AES_256_CBC_SHA,
}

// tlsConfig maps the user-facing TLS setting to a TLS configuration (nil for
// no TLS) and whether an unencrypted connection is acceptable when the
// server has no TLS support.
func tlsConfig(mode string) (cfg *tls.Config, fallback bool, err error) {
	switch mode {
	case "", "false", "off":
		return nil, false, nil
	case "preferred", "skip-verify", "true":
	default:
		return nil, false, fmt.Errorf("invalid tls mode %q", mode)
	}
	cfg = &tls.Config{InsecureSkipVerify: mode != "true"}
	seen := map[uint16]bool{}
	for _, suite := range tls.CipherSuites() {
		cfg.CipherSuites = append(cfg.CipherSuites, suite.ID)
		seen[suite.ID] = true
	}
	for _, id := range legacySuites {
		if !seen[id] {
			cfg.CipherSuites = append(cfg.CipherSuites, id)
		}
	}
	return cfg, mode == "preferred", nil
}

// Open connects and reads the server version. It opens exactly one
// connection and never more.
func Open(ctx context.Context, o Options) (*Client, error) {
	cfg := mysql.NewConfig()
	cfg.User = o.User
	cfg.Passwd = o.Password
	cfg.DBName = o.Database
	cfg.Timeout = 10 * time.Second
	cfg.ReadTimeout = 30 * time.Second
	cfg.WriteTimeout = 30 * time.Second
	if o.Socket != "" {
		cfg.Net = "unix"
		cfg.Addr = o.Socket
	} else {
		cfg.Net = "tcp"
		cfg.Addr = net.JoinHostPort(o.Host, strconv.Itoa(o.Port))
		var err error
		if cfg.TLS, cfg.AllowFallbackToPlaintext, err = tlsConfig(o.TLS); err != nil {
			return nil, err
		}
	}
	connector, err := mysql.NewConnector(cfg)
	if err != nil {
		return nil, err
	}
	pool := sql.OpenDB(connector)
	pool.SetMaxOpenConns(1)
	pool.SetMaxIdleConns(1)

	c := &Client{db: pool}
	var rawVersion string
	var perfSchema bool
	err = pool.QueryRowContext(ctx, "SELECT @@version, @@performance_schema, @@hostname").
		Scan(&rawVersion, &perfSchema, &c.hostname)
	if err != nil {
		pool.Close()
		return nil, err
	}
	if c.version, err = ParseVersion(rawVersion); err != nil {
		pool.Close()
		return nil, err
	}
	c.caps = CapsFor(c.version, perfSchema)
	return c, nil
}

// Close closes the connection.
func (c *Client) Close() error { return c.db.Close() }

// Version returns the server version.
func (c *Client) Version() Version { return c.version }

// Hostname returns the server's own host name.
func (c *Client) Hostname() string { return c.hostname }

// Caps returns the current capabilities, including the thread source in use.
func (c *Client) Caps() Caps {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.caps
}

// querier is the connection pool or a transaction on it.
type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// queryRows runs a query and returns each row as column name -> value.
// NULL values are left out of the map.
func (c *Client) queryRows(ctx context.Context, query string, lowerKeys bool) ([]string, []map[string]string, error) {
	return queryRowsOn(ctx, c.db, query, lowerKeys)
}

func queryRowsOn(ctx context.Context, q querier, query string, lowerKeys bool) ([]string, []map[string]string, error) {
	rows, err := q.QueryContext(ctx, query)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, nil, err
	}
	if lowerKeys {
		for i := range cols {
			cols[i] = strings.ToLower(cols[i])
		}
	}
	values := make([]sql.NullString, len(cols))
	targets := make([]any, len(cols))
	for i := range values {
		targets[i] = &values[i]
	}
	var out []map[string]string
	for rows.Next() {
		if err := rows.Scan(targets...); err != nil {
			return nil, nil, err
		}
		row := make(map[string]string, len(cols))
		for i, v := range values {
			if v.Valid {
				row[cols[i]] = v.String
			}
		}
		out = append(out, row)
	}
	return cols, out, rows.Err()
}

func threadFromRow(row map[string]string) proc.Thread {
	id, _ := strconv.ParseUint(row["id"], 10, 64)
	secs, _ := strconv.ParseInt(row["time"], 10, 64)
	return proc.Thread{
		ID:      id,
		User:    row["user"],
		Host:    row["host"],
		DB:      row["db"],
		Command: row["command"],
		Time:    secs,
		State:   row["state"],
		Info:    row["info"],
	}
}

// isServerError reports whether err was returned by the server (for example
// a missing privilege) as opposed to a network or timeout failure.
func isServerError(err error) bool {
	var myErr *mysql.MySQLError
	return errors.As(err, &myErr)
}

// withoutOwnProcesslistQuery drops the row for the connection that ran
// SHOW PROCESSLIST, which is our own. It is recognised by its statement, so it
// stays correct if the connection is re-established with a new ID.
func withoutOwnProcesslistQuery(threads []proc.Thread) []proc.Thread {
	out := threads[:0:0]
	for _, t := range threads {
		info := strings.ToUpper(strings.TrimSpace(t.Info))
		if info == "SHOW PROCESSLIST" || info == "SHOW FULL PROCESSLIST" {
			continue
		}
		out = append(out, t)
	}
	return out
}

// Threads returns the thread list, without mysqltop's own connection. If the
// performance_schema source is not usable (no privilege, or the table is
// missing) it falls back to SHOW PROCESSLIST for the rest of the session.
func (c *Client) Threads(ctx context.Context) ([]proc.Thread, error) {
	src := c.Caps().ThreadSource
	_, rows, err := c.queryRows(ctx, threadsQuery(src, infoLen), true)
	if err != nil && src != SourceShowProcesslist && isServerError(err) {
		c.mu.Lock()
		c.caps.ThreadSource = SourceShowProcesslist
		c.mu.Unlock()
		src = SourceShowProcesslist
		_, rows, err = c.queryRows(ctx, threadsQuery(src, infoLen), true)
	}
	if err != nil {
		return nil, err
	}
	threads := make([]proc.Thread, 0, len(rows))
	for _, row := range rows {
		threads = append(threads, threadFromRow(row))
	}
	if src == SourceShowProcesslist {
		threads = withoutOwnProcesslistQuery(threads)
	}
	return threads, nil
}

func sampleValue(s string) (uint64, bool) {
	n, err := strconv.ParseUint(s, 10, 64)
	return n, err == nil
}

// Status reads the status counters the header needs, plus the Com_* counters
// when withCommands is set.
func (c *Client) Status(ctx context.Context, withCommands bool) (stats.Sample, error) {
	rows, err := c.db.QueryContext(ctx, statusQuery(c.Caps(), withCommands))
	if err != nil {
		return stats.Sample{}, err
	}
	defer rows.Close()
	sample := stats.Sample{Values: make(map[string]uint64, 32)}
	for rows.Next() {
		var name, value string
		if err := rows.Scan(&name, &value); err != nil {
			return stats.Sample{}, err
		}
		if n, ok := sampleValue(value); ok {
			sample.Values[name] = n
		}
	}
	sample.At = time.Now()
	return sample, rows.Err()
}

// Replica returns the replication status, or nil if this server is not a
// replica. The first call decides: if the server is not a replica, or the
// account may not ask, no further replication queries are sent.
func (c *Client) Replica(ctx context.Context) (*ReplicaStatus, error) {
	c.mu.Lock()
	state, caps := c.replica, c.caps
	c.mu.Unlock()
	if state == replicaNo {
		return nil, nil
	}
	_, rows, err := c.queryRows(ctx, replicaQuery(caps), false)
	if state == replicaUnknown {
		next := replicaYes
		switch {
		case err != nil && !isServerError(err):
			return nil, err // network trouble: decide next time
		case err != nil || len(rows) == 0:
			next = replicaNo
		}
		c.mu.Lock()
		c.replica = next
		c.mu.Unlock()
		if next == replicaNo {
			return nil, nil
		}
	}
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	status := parseReplicaStatus(rows[0])
	return &status, nil
}

// psInfoLimit is how many bytes of a running statement performance_schema
// keeps per thread. The limit is fixed in the server.
const psInfoLimit = 1024

// MaybeTruncated reports whether statement text read from performance_schema
// has probably been cut off: it is at the limit, or just under it where the
// server stopped short to avoid splitting a multi-byte character.
func MaybeTruncated(statement string) bool {
	return len(statement) >= psInfoLimit-4 && len(statement) <= psInfoLimit
}

// FullQuery returns the whole statement a thread is running, or "" if the
// thread is gone or idle.
//
// It reads performance_schema first, which takes no mutex but keeps only the
// first 1024 bytes. Only when the text looks cut off does it run
// SHOW FULL PROCESSLIST, which has the whole statement but briefly holds the
// server's thread mutex. That happens once per key press, never on a refresh.
func (c *Client) FullQuery(ctx context.Context, id uint64) (string, error) {
	fromPS := ""
	if c.Caps().ThreadSource != SourceShowProcesslist {
		q := fmt.Sprintf("SELECT PROCESSLIST_INFO AS info FROM performance_schema.threads WHERE PROCESSLIST_ID = %d", id)
		_, rows, err := c.queryRows(ctx, q, true)
		switch {
		case err == nil && len(rows) == 0:
			return "", nil
		case err == nil:
			fromPS = rows[0]["info"]
			if !MaybeTruncated(fromPS) {
				return fromPS, nil
			}
		case !isServerError(err):
			return "", err
		}
	}
	_, rows, err := c.queryRows(ctx, "SHOW FULL PROCESSLIST", true)
	if err != nil {
		if fromPS != "" && isServerError(err) {
			return fromPS, nil
		}
		return "", err
	}
	want := strconv.FormatUint(id, 10)
	for _, row := range rows {
		if row["id"] == want && row["info"] != "" {
			return row["info"], nil
		}
	}
	return fromPS, nil
}

// errReadOnlyTransaction is the server's "Cannot execute statement in a READ
// ONLY transaction".
const errReadOnlyTransaction = 1792

// Explain runs EXPLAIN for a statement in the given database. The statement
// was written by another session, so explainGuard decides whether and how it
// may run; the transaction it runs in is always rolled back.
func (c *Client) Explain(ctx context.Context, database, query string) (*Table, error) {
	readOnly, err := explainGuard(c.version, query)
	if err != nil {
		return nil, err
	}
	tx, err := c.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: readOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() //nolint:errcheck // nothing to undo, and nothing to do if it fails
	if database != "" {
		use := "USE `" + strings.ReplaceAll(database, "`", "``") + "`"
		if _, err := tx.ExecContext(ctx, use); err != nil {
			return nil, err
		}
	}
	cols, rows, err := queryRowsOn(ctx, tx, "EXPLAIN "+query, false)
	var myErr *mysql.MySQLError
	if errors.As(err, &myErr) && myErr.Number == errReadOnlyTransaction {
		return nil, fmt.Errorf("stopped: this statement writes data, or calls a function that does, "+
			"so explaining it could change data on the server (%w)", err)
	}
	if err != nil {
		return nil, err
	}
	table := &Table{Columns: cols}
	for _, row := range rows {
		line := make([]string, len(cols))
		for i, col := range cols {
			if v, ok := row[col]; ok {
				line[i] = v
			} else {
				line[i] = "NULL"
			}
		}
		table.Rows = append(table.Rows, line)
	}
	return table, nil
}

// Kill terminates a connection.
func (c *Client) Kill(ctx context.Context, id uint64) error {
	_, err := c.db.ExecContext(ctx, fmt.Sprintf("KILL %d", id))
	return err
}
