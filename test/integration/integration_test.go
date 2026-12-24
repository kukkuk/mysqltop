//go:build integration

// Package integration runs mysqltop's client against real MySQL servers.
// See docker-compose.yml in this directory for how to run it.
package integration

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	_ "github.com/go-sql-driver/mysql"

	"mysqltop/internal/db"
	"mysqltop/internal/proc"
	"mysqltop/internal/ui"
)

const limitedPassword = "limited-test"

type target struct {
	label string // "5.7", "8.0" or "8.4"
	host  string
	port  int
}

func targets(t *testing.T) []target {
	spec := os.Getenv("MYSQLTOP_TEST_TARGETS")
	if spec == "" {
		spec = "5.7=127.0.0.1:33057,8.0=127.0.0.1:33080,8.4=127.0.0.1:33084"
	}
	var out []target
	for _, item := range strings.Split(spec, ",") {
		label, addr, ok := strings.Cut(item, "=")
		if !ok {
			t.Fatalf("bad target %q", item)
		}
		host, portText, err := net.SplitHostPort(addr)
		if err != nil {
			t.Fatalf("bad target address %q: %v", addr, err)
		}
		port, err := strconv.Atoi(portText)
		if err != nil {
			t.Fatalf("bad target port %q", portText)
		}
		out = append(out, target{label: label, host: host, port: port})
	}
	return out
}

func rootPassword() string {
	if pw := os.Getenv("MYSQLTOP_TEST_PASSWORD"); pw != "" {
		return pw
	}
	return "mysqltop-test"
}

func ctx(t *testing.T) context.Context {
	c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return c
}

// open connects, retrying while the server finishes starting.
func open(t *testing.T, tg target, user, password, tls string) *db.Client {
	t.Helper()
	deadline := time.Now().Add(90 * time.Second)
	for {
		c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		client, err := db.Open(c, db.Options{User: user, Password: password, Host: tg.host, Port: tg.port, TLS: tls})
		cancel()
		if err == nil {
			t.Cleanup(func() { client.Close() })
			return client
		}
		if time.Now().After(deadline) {
			t.Fatalf("cannot connect to %s as %s: %v", tg.label, user, err)
		}
		time.Sleep(2 * time.Second)
	}
}

// raw opens a plain connection pool for test setup, separate from the client.
func raw(t *testing.T, tg target) *sql.DB {
	t.Helper()
	// No TLS here: the driver's built-in TLS modes cannot complete a handshake
	// with MySQL 5.7 (see legacySuites in internal/db), and this is test setup.
	dsn := fmt.Sprintf("root:%s@tcp(%s)/?tls=false", rootPassword(), net.JoinHostPort(tg.host, strconv.Itoa(tg.port)))
	pool, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Close() })
	return pool
}

func TestServers(t *testing.T) {
	for _, tg := range targets(t) {
		t.Run(tg.label, func(t *testing.T) {
			client := open(t, tg, "root", rootPassword(), "preferred")

			t.Run("version and capabilities", func(t *testing.T) {
				v := client.Version()
				if got := fmt.Sprintf("%d.%d", v.Major, v.Minor); got != tg.label {
					t.Fatalf("server is %s, expected %s", v.Raw, tg.label)
				}
				caps := client.Caps()
				wantSource := db.SourcePSProcesslist
				if tg.label == "5.7" {
					wantSource = db.SourcePSThreads
				}
				if caps.ThreadSource != wantSource {
					t.Errorf("thread source = %v, want %v", caps.ThreadSource, wantSource)
				}
				if caps.QueryCache != (tg.label == "5.7") {
					t.Errorf("QueryCache = %v", caps.QueryCache)
				}
				if caps.ReplicaSyntax != (tg.label != "5.7") {
					t.Errorf("ReplicaSyntax = %v", caps.ReplicaSyntax)
				}
				if client.Hostname() == "" {
					t.Error("hostname is empty")
				}
			})

			t.Run("status", func(t *testing.T) {
				sample, err := client.Status(ctx(t), false)
				if err != nil {
					t.Fatal(err)
				}
				for _, name := range []string{"Uptime", "Questions", "Threads_connected", "Com_select", "Bytes_sent",
					"Innodb_buffer_pool_read_requests", "Key_read_requests"} {
					if _, ok := sample.Values[name]; !ok {
						t.Errorf("status is missing %s", name)
					}
				}
				if _, ok := sample.Values["Qcache_hits"]; ok != (tg.label == "5.7") {
					t.Errorf("Qcache_hits present = %v", ok)
				}
				if len(sample.Values) > 20 {
					t.Errorf("the header query returned %d counters; it should only ask for what it shows", len(sample.Values))
				}

				full, err := client.Status(ctx(t), true)
				if err != nil {
					t.Fatal(err)
				}
				if _, ok := full.Values["Com_show_status"]; !ok || len(full.Values) < 50 {
					t.Errorf("command counters missing: %d values", len(full.Values))
				}
			})

			t.Run("threads, full query, kill", func(t *testing.T) {
				victim := raw(t, tg)
				conn, err := victim.Conn(ctx(t))
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close()
				// Longer than the 1024 bytes performance_schema keeps per thread.
				padding := strings.Repeat("x", 3000)
				statement := fmt.Sprintf("SELECT SLEEP(60) /* mysqltop-marker %s end-of-marker */", padding)
				done := make(chan error, 1)
				go func() {
					var result sql.NullInt64
					done <- conn.QueryRowContext(context.Background(), statement).Scan(&result)
				}()

				var found *proc.Thread
				for deadline := time.Now().Add(15 * time.Second); found == nil && time.Now().Before(deadline); {
					threads, err := client.Threads(ctx(t))
					if err != nil {
						t.Fatal(err)
					}
					for i, th := range threads {
						if strings.Contains(th.Info, "CONNECTION_ID()") || strings.EqualFold(th.Info, "SHOW PROCESSLIST") {
							t.Errorf("mysqltop's own connection is in the thread list: %+v", th)
						}
						if strings.Contains(th.Info, "mysqltop-marker") {
							found = &threads[i]
						}
					}
					if found == nil {
						time.Sleep(200 * time.Millisecond)
					}
				}
				if found == nil {
					t.Fatal("the sleeping query never appeared in the thread list")
				}
				if found.User != "root" || found.Command != "Query" || found.ID == 0 {
					t.Errorf("unexpected thread: %+v", *found)
				}
				if strings.Contains(found.Info, "end-of-marker") {
					t.Error("the thread list should carry truncated statement text")
				}

				full, err := client.FullQuery(ctx(t), found.ID)
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(full, "end-of-marker") {
					t.Errorf("FullQuery should return the whole statement, got %d bytes", len(full))
				}

				if err := client.Kill(ctx(t), found.ID); err != nil {
					t.Fatal(err)
				}
				select {
				case err := <-done:
					if err == nil {
						t.Error("the killed connection's query should fail")
					}
				case <-time.After(15 * time.Second):
					t.Error("the query was still running 15s after KILL")
				}
			})

			t.Run("explain", func(t *testing.T) {
				plan, err := client.Explain(ctx(t), "mysql", "SELECT * FROM user WHERE User = 'root'")
				if err != nil {
					t.Fatal(err)
				}
				if len(plan.Rows) == 0 || !contains(plan.Columns, "table") {
					t.Errorf("unexpected plan: %+v", plan)
				}
				if _, err := client.Explain(ctx(t), "", "ANALYZE SELECT SLEEP(5)"); err == nil {
					t.Error("non-data statements must be refused")
				}
				// The client must still work after Explain changed the default database.
				if _, err := client.Threads(ctx(t)); err != nil {
					t.Errorf("Threads after Explain: %v", err)
				}
			})

			t.Run("not a replica", func(t *testing.T) {
				for i := 0; i < 2; i++ {
					status, err := client.Replica(ctx(t))
					if err != nil || status != nil {
						t.Errorf("call %d: Replica() = %+v, %v; want nil, nil", i, status, err)
					}
				}
			})

			t.Run("without tls", func(t *testing.T) {
				plain := open(t, tg, "root", rootPassword(), "false")
				if _, err := plain.Status(ctx(t), false); err != nil {
					t.Error(err)
				}
			})

			t.Run("account without privileges", func(t *testing.T) {
				setup := raw(t, tg)
				for _, stmt := range []string{
					"DROP USER IF EXISTS 'limited'@'%'",
					fmt.Sprintf("CREATE USER 'limited'@'%%' IDENTIFIED BY '%s'", limitedPassword),
				} {
					if _, err := setup.ExecContext(ctx(t), stmt); err != nil {
						t.Fatalf("%s: %v", stmt, err)
					}
				}
				limited := open(t, tg, "limited", limitedPassword, "preferred")
				threads, err := limited.Threads(ctx(t))
				if err != nil {
					t.Fatalf("Threads should fall back instead of failing: %v", err)
				}
				// Without PROCESS an account sees only its own thread, and
				// mysqltop hides its own connection, so the list is empty.
				if len(threads) != 0 {
					t.Errorf("expected no threads for an unprivileged account, got %+v", threads)
				}
				t.Logf("thread source for an unprivileged account: %v", limited.Caps().ThreadSource)
				if _, err := limited.Status(ctx(t), false); err != nil {
					t.Errorf("Status: %v", err)
				}
				if status, err := limited.Replica(ctx(t)); err != nil || status != nil {
					t.Errorf("Replica() = %+v, %v; want nil, nil", status, err)
				}
				if _, err := limited.FullQuery(ctx(t), 1); err != nil {
					t.Errorf("FullQuery: %v", err)
				}
			})
		})
	}
}

// TestSocketAuth logs in through the Unix socket as an account that uses the
// auth_socket plugin: no password, the server trusts the operating system
// user on the other end of the socket. It needs the servers' sockets, so it
// only runs where MYSQLTOP_TEST_SOCKETS is set (the compose "tests" service).
func TestSocketAuth(t *testing.T) {
	spec := os.Getenv("MYSQLTOP_TEST_SOCKETS")
	if spec == "" {
		t.Skip("MYSQLTOP_TEST_SOCKETS is not set")
	}
	sockets := map[string]string{}
	for _, item := range strings.Split(spec, ",") {
		label, path, _ := strings.Cut(item, "=")
		sockets[label] = path
	}
	osUser := "root" // the tests container runs as root, so the account must be root@localhost

	for _, tg := range targets(t) {
		socket, ok := sockets[tg.label]
		if !ok {
			continue
		}
		t.Run(tg.label, func(t *testing.T) {
			open(t, tg, "root", rootPassword(), "preferred") // wait for the server
			setup := raw(t, tg)
			passwordPlugin := "caching_sha2_password"
			if tg.label == "5.7" {
				passwordPlugin = "mysql_native_password"
			}
			restore := fmt.Sprintf("ALTER USER '%s'@'localhost' IDENTIFIED WITH %s BY '%s'", osUser, passwordPlugin, rootPassword())
			if _, err := setup.ExecContext(ctx(t), restore); err != nil {
				t.Fatalf("resetting the account: %v", err)
			}
			t.Cleanup(func() {
				c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				if _, err := setup.ExecContext(c, restore); err != nil {
					t.Errorf("restoring the account: %v", err)
				}
			})

			connect := func() (*db.Client, error) {
				c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				return db.Open(c, db.Options{User: osUser, Socket: socket})
			}

			// With a password account, an empty password over the socket is refused.
			if client, err := connect(); err == nil {
				client.Close()
				t.Fatal("a password account accepted an empty password; the test proves nothing")
			}

			// Error 1125 means the plugin is already installed.
			if _, err := setup.ExecContext(ctx(t), "INSTALL PLUGIN auth_socket SONAME 'auth_socket.so'"); err != nil &&
				!strings.Contains(err.Error(), "1125") {
				t.Fatalf("installing auth_socket: %v", err)
			}
			alter := fmt.Sprintf("ALTER USER '%s'@'localhost' IDENTIFIED WITH auth_socket", osUser)
			if _, err := setup.ExecContext(ctx(t), alter); err != nil {
				t.Fatal(err)
			}

			client, err := connect()
			if err != nil {
				t.Fatalf("auth_socket login failed: %v", err)
			}
			defer client.Close()
			if _, err := client.Status(ctx(t), false); err != nil {
				t.Errorf("Status: %v", err)
			}
			// A client's own connection is hidden from its thread list, so
			// look for the first socket connection from a second one.
			observer, err := connect()
			if err != nil {
				t.Fatalf("second auth_socket login failed: %v", err)
			}
			defer observer.Close()
			threads, err := observer.Threads(ctx(t))
			if err != nil {
				t.Fatalf("Threads: %v", err)
			}
			viaSocket := false
			for _, th := range threads {
				if th.User == osUser && th.Host == "localhost" {
					viaSocket = true
				}
			}
			if !viaSocket {
				t.Errorf("no %s@localhost thread in the list: %+v", osUser, threads)
			}
		})
	}
}

// runUI runs the real interactive program without a terminal, feeds it key
// presses with a pause after each, quits, and returns the final screen.
func runUI(t *testing.T, client *db.Client, keys ...tea.KeyPressMsg) string {
	t.Helper()
	model := ui.New(client, ui.Options{Delay: time.Second, HideIdle: true})
	program := tea.NewProgram(model, tea.WithInput(nil), tea.WithOutput(io.Discard),
		tea.WithWindowSize(140, 50), tea.WithoutSignals())
	go func() {
		time.Sleep(2500 * time.Millisecond) // let a few refreshes happen
		for _, k := range keys {
			program.Send(k)
			time.Sleep(1500 * time.Millisecond)
		}
		program.Quit()
	}()
	final, err := program.Run()
	if err != nil {
		t.Fatalf("program: %v", err)
	}
	return ansi.Strip(final.(ui.Model).View().Content)
}

// TestExplainKey presses e on a running statement in the real program. A
// statement that can be explained must show its plan; one that cannot must
// say why.
func TestExplainKey(t *testing.T) {
	cases := []struct {
		name      string
		statement string
		want      []string
	}{
		{
			"plan",
			"SELECT SLEEP(8), COUNT(*) FROM mysql.user WHERE User = 'explain-marker'",
			[]string{"Execution plan (EXPLAIN)", "select_type", "SIMPLE", "user"},
		},
		{
			// Longer than the 1024 bytes performance_schema keeps per thread.
			"long statement",
			"SELECT SLEEP(8), COUNT(*) FROM mysql.user WHERE User = 'explain-marker' AND User NOT IN ('" +
				strings.Repeat("y", 3000) + "')",
			[]string{"Execution plan (EXPLAIN)", "select_type", "SIMPLE"},
		},
		{
			"refusal",
			"DO SLEEP(8) /* explain-marker */",
			[]string{"Explain failed", "can be explained"},
		},
	}
	for _, tg := range targets(t) {
		for _, c := range cases {
			t.Run(tg.label+"/"+c.name, func(t *testing.T) {
				client := open(t, tg, "root", rootPassword(), "preferred")
				conn, err := raw(t, tg).Conn(ctx(t))
				if err != nil {
					t.Fatal(err)
				}
				running, stop := context.WithCancel(context.Background())
				defer stop()
				go func() { _, _ = conn.ExecContext(running, c.statement) }()

				// Home selects the longest-running thread, which is the statement above.
				screen := runUI(t, client, tea.KeyPressMsg{Code: tea.KeyHome}, tea.KeyPressMsg{Code: 'e', Text: "e"})
				if !strings.Contains(screen, "explain-marker") {
					t.Fatalf("the test statement was not the selected thread:\n%s", screen)
				}
				for _, want := range c.want {
					if !strings.Contains(screen, want) {
						t.Errorf("the screen is missing %q:\n%s", want, screen)
					}
				}
			})
		}
	}
}

// TestBatchMode builds and runs the real program against each server.
func TestBatchMode(t *testing.T) {
	for _, tg := range targets(t) {
		t.Run(tg.label, func(t *testing.T) {
			open(t, tg, "root", rootPassword(), "preferred") // wait for the server
			cmd := exec.Command("go", "run", "mysqltop/cmd/mysqltop",
				"--batch", "--host", tg.host, "--port", strconv.Itoa(tg.port), "--user", "root")
			cmd.Env = append(os.Environ(), "MYSQL_PWD="+rootPassword())
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("mysqltop --batch failed: %v\n%s", err, out)
			}
			t.Logf("\n%s", out)
			text := string(out)
			for _, want := range []string{"MySQL " + tg.label, "Queries", "Threads via performance_schema", "root"} {
				if !strings.Contains(text, want) {
					t.Errorf("output is missing %q", want)
				}
			}
			if strings.Contains(text, "CONNECTION_ID()") {
				t.Error("mysqltop's own connection is listed")
			}
			if strings.Contains(text, "\x1b") {
				t.Error("batch output contains escape codes")
			}
		})
	}
}

func contains(list []string, want string) bool {
	for _, s := range list {
		if strings.EqualFold(s, want) {
			return true
		}
	}
	return false
}

// TestExplainCannotChangeData guards the e key. On MySQL 5.7, EXPLAIN runs
// stored functions that the statement calls, so explaining another user's
// statement could change data with the rights of whoever pressed the key.
func TestExplainCannotChangeData(t *testing.T) {
	// Each of these calls a function that writes a row.
	hostile := []string{
		"SELECT * FROM t WHERE id = f()",
		"SELECT * FROM t WHERE id = (SELECT f())",
		"SELECT * FROM (SELECT f() AS x) d",
		"SELECT * FROM t WHERE id IN (SELECT f() FROM t)",
		"UPDATE t SET v = 1 WHERE id = f()",
		"DELETE FROM t WHERE id = f()",
		"INSERT INTO t SELECT f() + 10, 0",
		"REPLACE INTO t SELECT f() + 10, 0",
	}
	// Ordinary reads must still get a plan on every server.
	reads := []string{
		"SELECT * FROM t WHERE id = 1",
		"SELECT COUNT(*) FROM t JOIN t AS t2 ON t2.id = t.v",
		"SELECT * FROM t WHERE id = 1 FOR UPDATE",
		"SELECT * FROM t WHERE id = 1 LOCK IN SHARE MODE",
	}
	// Ordinary writes get a plan from 8.0 on. Before that the server cannot
	// explain them safely, so they are refused. Either way nothing may run.
	writes := []string{
		"UPDATE t SET v = 1 WHERE id = 1",
		"DELETE FROM t WHERE id = 1",
		"INSERT INTO t VALUES (9, 9)",
		"INSERT INTO t SELECT id + 10, v FROM t",
		"REPLACE INTO t VALUES (1, 9)",
	}
	for _, tg := range targets(t) {
		t.Run(tg.label, func(t *testing.T) {
			pool := raw(t, tg)
			c := ctx(t)
			t.Cleanup(func() {
				if _, err := pool.Exec("DROP DATABASE IF EXISTS explain_guard"); err != nil {
					t.Logf("cleanup: %v", err)
				}
			})
			for _, s := range []string{
				"DROP DATABASE IF EXISTS explain_guard",
				"CREATE DATABASE explain_guard",
				"CREATE TABLE explain_guard.t (id INT PRIMARY KEY, v INT NOT NULL)",
				"INSERT INTO explain_guard.t VALUES (1, 0), (2, 0), (3, 0)",
				"CREATE TABLE explain_guard.log (n INT)",
				"CREATE FUNCTION explain_guard.f() RETURNS INT DETERMINISTIC SQL SECURITY INVOKER " +
					"BEGIN INSERT INTO explain_guard.log VALUES (1); RETURN 1; END",
			} {
				if _, err := pool.ExecContext(c, s); err != nil {
					t.Fatalf("%s: %v", s, err)
				}
			}
			unchanged := func(statement string) {
				t.Helper()
				var logged, rows, sum int
				if err := pool.QueryRowContext(c, "SELECT COUNT(*) FROM explain_guard.log").Scan(&logged); err != nil {
					t.Fatal(err)
				}
				if err := pool.QueryRowContext(c, "SELECT COUNT(*), COALESCE(SUM(v), 0) FROM explain_guard.t").Scan(&rows, &sum); err != nil {
					t.Fatal(err)
				}
				if logged != 0 {
					t.Errorf("explaining %q ran the function %d time(s)", statement, logged)
					if _, err := pool.ExecContext(c, "TRUNCATE explain_guard.log"); err != nil {
						t.Fatal(err)
					}
				}
				if rows != 3 || sum != 0 {
					t.Errorf("explaining %q changed the table: %d rows, sum %d", statement, rows, sum)
				}
			}

			client := open(t, tg, "root", rootPassword(), "preferred")
			for _, s := range hostile {
				_, err := client.Explain(c, "explain_guard", s)
				t.Logf("%-50s -> %v", s, err)
				unchanged(s)
			}
			for _, s := range reads {
				plan, err := client.Explain(c, "explain_guard", s)
				if err != nil {
					t.Errorf("explain %q: %v", s, err)
				} else if len(plan.Rows) == 0 {
					t.Errorf("explain %q returned no plan", s)
				}
				unchanged(s)
			}
			for _, s := range writes {
				plan, err := client.Explain(c, "explain_guard", s)
				switch {
				case tg.label == "5.7" && err == nil:
					t.Errorf("explain %q must be refused on 5.7", s)
				case tg.label != "5.7" && err != nil:
					t.Errorf("explain %q: %v", s, err)
				case tg.label != "5.7" && len(plan.Rows) == 0:
					t.Errorf("explain %q returned no plan", s)
				}
				unchanged(s)
			}
			// The connection must be usable, and not left inside a transaction.
			if _, err := client.Threads(c); err != nil {
				t.Errorf("threads after explain: %v", err)
			}
		})
	}
}
