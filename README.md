# mysqltop

A `top`-style monitor for MySQL, modelled on the original
[mytop](https://github.com/warlock/mytop). It works with MySQL 5.7, 8.0 and
8.4, and builds to a single static Linux executable.

## Build

```bash
make build
```

This writes `bin/mysqltop`, a static binary with no runtime dependencies. Copy
it wherever you need it.

## Use

```bash
bin/mysqltop -h db.example.test -u monitor -p
```

| Option | Meaning |
|---|---|
| `-u`, `--user NAME` | MySQL user (default: `$USER`, else `root`) |
| `-p`, `--prompt` | prompt for the password |
| `-h`, `--host HOST` | server host (default: `localhost`) |
| `-P`, `--port PORT` | server port (default: 3306) |
| `-S`, `--socket PATH` | connect through a Unix socket |
| `-d`, `--db NAME` | default database |
| `--tls MODE` | `false`, `preferred` (default), `skip-verify` or `true` |
| `-s`, `--delay SECONDS` | seconds between refreshes, minimum 1 (default: 5) |
| `-i`, `--hide-idle` | start with idle threads hidden |
| `-b`, `--batch` | print one snapshot and exit |
| `--view-only` | never send `EXPLAIN` or `KILL`: the `e` and `k` keys are off |
| `--config PATH` | config file (default: `~/.mytop`) |

The password cannot be given as an argument, because arguments are visible to
other users in the process list. It is read from the config file, the
`MYSQL_PWD` environment variable, or the `-p` prompt.

### Socket authentication

Accounts that use the `auth_socket` plugin log in through the Unix socket
with no password; the server trusts the operating system user. Run mysqltop
on the database host as that user and point it at the socket:

```bash
sudo bin/mysqltop -S /var/run/mysqld/mysqld.sock -u root
```

The MySQL user name must match the operating system user, which is why the
example uses `sudo` for `root`. This does not work over TCP.

### Config file

`~/.mytop` uses mytop's `key=value` format. Keys: `user`, `pass`, `host`,
`port`, `socket`, `db`, `delay`, `idle` (`0` hides idle threads), `tls` and
`view-only` (`1` turns view-only mode on). Keep it private:
`chmod 600 ~/.mytop`.

### Keys

| Key | Action |
|---|---|
| `↑` `↓` `PgUp` `PgDn` | select a thread, or scroll |
| `Enter`, `f` | show the selected thread's full statement |
| `e` | explain the selected thread's statement |
| `k` | kill the selected thread (asks first) |
| `u` `d` `h` | filter by user, database or host |
| `F` | clear the filters |
| `i` | show or hide idle threads |
| `Tab` | sort by the next column |
| `o` | reverse the sort order |
| `c` | command summary |
| `t`, `Esc` | back to the thread list |
| `s` | change the refresh delay |
| `p` | pause or resume |
| `Space`, `r` | refresh now |
| `?` | help |
| `q`, `Ctrl+C` | quit |

Active threads turn yellow after 10 seconds and red after 60.

The statement view highlights SQL: keywords, functions, strings, numbers,
comments and quoted names each get their own colour. Colours follow your
terminal's palette, and are dropped when `NO_COLOR` is set.

## Privileges

Any account can connect, but it sees more with:

- `PROCESS`, to see other users' threads;
- `SELECT` on `performance_schema`, to read the thread list without taking
  the server's thread mutex (see below);
- `REPLICATION CLIENT`, to show replication status;
- `CONNECTION_ADMIN` (8.x) or `SUPER` (5.7), to kill other users' threads.

## Security

mysqltop listens on nothing, writes no files and starts no other programs. It
does show you text written by other database users, and two keys act on their
sessions, so it takes these precautions.

**Text from the server.** Statements, account names, schema names and error
messages are other users' input. Control characters in them are replaced with
`�` before anything is shown, so that text cannot move the cursor, change the
window title or otherwise drive your terminal. `EXPLAIN` still receives the
statement exactly as the server reported it.

**Explain.** `e` runs another session's statement through `EXPLAIN` with
*your* rights. On MySQL 5.7 `EXPLAIN` is not passive: it runs stored
functions the statement calls. So:

- `SELECT` and `WITH` statements are explained inside a read-only
  transaction, in which the server refuses any change to table data. A
  statement that calls a function which writes is refused instead of
  explained.
- `INSERT`, `UPDATE`, `DELETE` and `REPLACE` cannot be explained inside a
  read-only transaction. On 5.7 they are therefore not explained at all. From
  8.0, where `EXPLAIN` no longer runs that code, they are explained in a
  transaction that is rolled back.

A read-only transaction stops changes to tables. It does not stop everything
a stored function could do with a privileged account, such as `SET GLOBAL`.

**View-only mode.** `--view-only`, or `view-only=1` in the config file, turns
`e` and `k` off: mysqltop then sends nothing but its status and thread list
queries. Use it whenever you connect as an administrator, for example as
`root` through `auth_socket`.

**Least privilege.** For everyday use, give mysqltop its own account with only
the privileges listed above. `EXPLAIN` then works only for tables that account
can read.

## Load on the server

mysqltop is built to cost the server as little as possible.

- It uses one connection and never opens a second.
- It reads the thread list from `performance_schema.threads` (5.7) or
  `performance_schema.processlist` (8.0.22 and later), which do not hold the
  global mutex that `SHOW PROCESSLIST` does. If performance schema is off or
  the account lacks access, it falls back to `SHOW PROCESSLIST`. The header
  shows which source is in use.
- Each refresh asks only for the status counters on screen. The `Com_*`
  counters are read only while the command summary is open, and the thread
  list is not read while it is.
- The thread list carries the first 200 characters of each statement. The
  full text is read for one thread, when you open it. Performance schema
  keeps only the first 1024 bytes of a running statement, so for a longer one
  mysqltop runs a single `SHOW FULL PROCESSLIST` to get the rest. That is
  the only time it takes the thread mutex when performance schema is in use.
- mysqltop's own connection is left out of the thread list. The header's
  thread counts come from the server and still include it.
- A refresh is skipped if the previous one has not finished, so queries never
  stack up on a slow server. Every query has a 10 second timeout.
- `EXPLAIN` runs only when you press `e`, and only for `SELECT`, `INSERT`,
  `UPDATE`, `DELETE`, `REPLACE` and `WITH` statements. It runs in a short
  transaction that is always rolled back (see Security).
- It never runs `FLUSH STATUS` or changes any server setting. The only
  statements that change anything are `KILL`, after you confirm, and `USE`
  on its own connection before an `EXPLAIN`.

If the server is set to serve `SHOW PROCESSLIST` from performance schema
(`performance_schema_show_processlist=ON`, off by default), statements over
1024 bytes cannot be read in full. mysqltop then shows what it has and says
that the statement was cut off if you try to explain it.

## Version differences

| | 5.7 | 8.0 | 8.4 |
|---|---|---|---|
| Thread list | `performance_schema.threads` | `performance_schema.processlist` (8.0.22+) | `performance_schema.processlist` |
| Replication status | `SHOW SLAVE STATUS` | `SHOW REPLICA STATUS` (8.0.22+) | `SHOW REPLICA STATUS` |
| Query cache hits | shown | not available | not available |
| Explain `INSERT`, `UPDATE`, `DELETE`, `REPLACE` | refused (see Security) | yes | yes |

MySQL 5.7 only offers TLS cipher suites with RSA key exchange, which Go no
longer enables by default. mysqltop enables them so that TLS to 5.7 works;
newer servers still negotiate the modern suites.

## Develop

```bash
make test
```

```bash
make lint
```

```bash
make integration
```

`make integration` starts MySQL 5.7, 8.0 and 8.4 in Docker and runs the client
against each. The containers stay up afterwards, published on
`127.0.0.1` ports 33057, 33080 and 33084 with the root password
`mysqltop-test`, so you can try the binary against them. Remove them with
`make integration-down`.

### Dependencies

- `github.com/go-sql-driver/mysql`: the MySQL driver.
- `charm.land/bubbletea/v2` and `charm.land/lipgloss/v2`: the terminal UI.
- `github.com/charmbracelet/x/ansi`: width-aware text truncation.
- `golang.org/x/term`: the password prompt.
