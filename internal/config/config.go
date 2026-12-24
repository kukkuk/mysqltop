// Package config builds the run configuration from defaults, a mytop-style
// config file, the environment and command-line flags, in that order.
package config

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// MinDelay is the fastest allowed refresh, to keep load on the server low.
const MinDelay = time.Second

// Config is everything needed to connect and run.
type Config struct {
	User           string
	Password       string
	Host           string
	Port           int
	Socket         string
	Database       string
	Delay          time.Duration
	HideIdle       bool
	TLS            string
	Batch          bool
	ViewOnly       bool
	PromptPassword bool
	ShowVersion    bool
}

// Sources are the outside inputs to Load, injectable for tests.
type Sources struct {
	Env    func(string) string
	Home   string
	Stderr io.Writer
}

// Usage is the help text for the command line.
const Usage = `Usage: mysqltop [options]

Connection:
  -u, --user NAME      MySQL user (default: $USER, else root)
  -p, --prompt         prompt for the password
  -h, --host HOST      server host (default: localhost)
  -P, --port PORT      server port (default: 3306)
  -S, --socket PATH    connect through a Unix socket instead of TCP
  -d, --db NAME        default database
      --tls MODE       false, preferred, skip-verify or true (default: preferred)

Display:
  -s, --delay SECONDS  seconds between refreshes, minimum 1 (default: 5)
  -i, --hide-idle      start with idle threads hidden
  -b, --batch          print one snapshot and exit

Safety:
      --view-only      never send EXPLAIN or KILL: the e and k keys are off

Other:
      --config PATH    config file (default: ~/.mytop)
      --version        print the version and exit
      --help           show this help

The password is read from the config file (pass=...), the MYSQL_PWD
environment variable, or a prompt (-p). It cannot be given as an argument.
`

var tlsModes = map[string]bool{"": true, "false": true, "off": true, "preferred": true, "skip-verify": true, "true": true}

// Load builds the configuration. Flags override the environment, which
// overrides the config file, which overrides the defaults.
func Load(args []string, src Sources) (Config, error) {
	c := Config{
		User:  src.Env("USER"),
		Host:  "localhost",
		Port:  3306,
		Delay: 5 * time.Second,
		TLS:   "preferred",
	}
	if c.User == "" {
		c.User = "root"
	}

	fs := flag.NewFlagSet("mysqltop", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	var (
		user, host, socket, database, tls, configPath string
		port                                          int
		delay                                         float64
		hideIdle, prompt, batch, version, viewOnly    bool
	)
	for _, name := range []string{"u", "user"} {
		fs.StringVar(&user, name, "", "")
	}
	for _, name := range []string{"h", "host"} {
		fs.StringVar(&host, name, "", "")
	}
	for _, name := range []string{"P", "port"} {
		fs.IntVar(&port, name, 0, "")
	}
	for _, name := range []string{"S", "socket"} {
		fs.StringVar(&socket, name, "", "")
	}
	for _, name := range []string{"d", "db"} {
		fs.StringVar(&database, name, "", "")
	}
	for _, name := range []string{"s", "delay"} {
		fs.Float64Var(&delay, name, 0, "")
	}
	for _, name := range []string{"i", "hide-idle"} {
		fs.BoolVar(&hideIdle, name, false, "")
	}
	for _, name := range []string{"p", "prompt"} {
		fs.BoolVar(&prompt, name, false, "")
	}
	for _, name := range []string{"b", "batch"} {
		fs.BoolVar(&batch, name, false, "")
	}
	fs.StringVar(&tls, "tls", "", "")
	fs.StringVar(&configPath, "config", "", "")
	fs.BoolVar(&version, "version", false, "")
	fs.BoolVar(&viewOnly, "view-only", false, "")
	if err := fs.Parse(args); err != nil {
		return c, err
	}
	if fs.NArg() > 0 {
		return c, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}

	path, explicit := configPath, configPath != ""
	if !explicit && src.Home != "" {
		path = filepath.Join(src.Home, ".mytop")
	}
	if path != "" {
		if err := loadFile(path, explicit, &c, src.Stderr); err != nil {
			return c, err
		}
	}

	if pw := src.Env("MYSQL_PWD"); pw != "" {
		c.Password = pw
	}

	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "u", "user":
			c.User = user
		case "h", "host":
			c.Host = host
		case "P", "port":
			c.Port = port
		case "S", "socket":
			c.Socket = socket
		case "d", "db":
			c.Database = database
		case "s", "delay":
			c.Delay = time.Duration(delay * float64(time.Second))
		case "i", "hide-idle":
			c.HideIdle = hideIdle
		case "p", "prompt":
			c.PromptPassword = prompt
		case "b", "batch":
			c.Batch = batch
		case "tls":
			c.TLS = tls
		case "version":
			c.ShowVersion = version
		case "view-only":
			c.ViewOnly = viewOnly
		}
	})

	return c, c.validate()
}

func (c Config) validate() error {
	if c.Delay < MinDelay {
		return fmt.Errorf("delay must be at least %v", MinDelay)
	}
	if c.Port < 1 || c.Port > 65535 {
		return fmt.Errorf("invalid port %d", c.Port)
	}
	if !tlsModes[c.TLS] {
		return fmt.Errorf("invalid tls mode %q (use false, preferred, skip-verify or true)", c.TLS)
	}
	return nil
}

// loadFile applies a key=value config file. A missing file is only an error
// when the path was given explicitly.
func loadFile(path string, explicit bool, c *Config, stderr io.Writer) error {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) && !explicit {
			return nil
		}
		return fmt.Errorf("config file: %w", err)
	}
	defer f.Close()

	hasPassword, err := parse(f, c)
	if err != nil {
		return fmt.Errorf("config file %s: %w", path, err)
	}
	if hasPassword {
		if info, err := f.Stat(); err == nil && info.Mode().Perm()&0o077 != 0 {
			fmt.Fprintf(stderr, "warning: %s contains a password and is readable by other users; run: chmod 600 %s\n", path, path)
		}
	}
	return nil
}

func parse(r io.Reader, c *Config) (hasPassword bool, err error) {
	scanner := bufio.NewScanner(r)
	for line := 1; scanner.Scan(); line++ {
		text := strings.TrimSpace(scanner.Text())
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		key, value, ok := strings.Cut(text, "=")
		if !ok {
			continue
		}
		key, value = strings.ToLower(strings.TrimSpace(key)), strings.TrimSpace(value)
		switch key {
		case "user":
			c.User = value
		case "pass", "password":
			c.Password = value
			hasPassword = value != ""
		case "host":
			c.Host = value
		case "socket":
			c.Socket = value
		case "db", "database":
			c.Database = value
		case "tls":
			c.TLS = value
		case "port":
			n, err := strconv.Atoi(value)
			if err != nil {
				return hasPassword, fmt.Errorf("line %d: port must be a number", line)
			}
			c.Port = n
		case "delay":
			n, err := strconv.ParseFloat(value, 64)
			if err != nil {
				return hasPassword, fmt.Errorf("line %d: delay must be a number of seconds", line)
			}
			c.Delay = time.Duration(n * float64(time.Second))
		case "idle":
			// mytop's "idle=1" shows idle threads; "idle=0" hides them.
			c.HideIdle = value == "0"
		case "view-only", "viewonly":
			// A safety switch: a value that is not understood is an error
			// rather than a silent "off".
			switch strings.ToLower(value) {
			case "1", "true", "yes", "on":
				c.ViewOnly = true
			case "0", "false", "no", "off":
				c.ViewOnly = false
			default:
				return hasPassword, fmt.Errorf("line %d: view-only must be 1 or 0", line)
			}
		}
	}
	return hasPassword, scanner.Err()
}
