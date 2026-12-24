package config

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func env(kv map[string]string) func(string) string {
	return func(k string) string { return kv[k] }
}

func writeFile(t *testing.T, dir, name, content string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDefaults(t *testing.T) {
	var stderr bytes.Buffer
	c, err := Load(nil, Sources{Env: env(map[string]string{"USER": "alice"}), Home: t.TempDir(), Stderr: &stderr})
	if err != nil {
		t.Fatal(err)
	}
	if c.User != "alice" || c.Host != "localhost" || c.Port != 3306 || c.Delay != 5*time.Second ||
		c.TLS != "preferred" || c.HideIdle || c.Batch || c.PromptPassword || c.Password != "" {
		t.Errorf("unexpected defaults: %+v", c)
	}
	if stderr.Len() != 0 {
		t.Errorf("unexpected warning: %s", stderr.String())
	}
}

func TestDefaultUserFallsBackToRoot(t *testing.T) {
	c, err := Load(nil, Sources{Env: env(nil), Home: t.TempDir(), Stderr: &bytes.Buffer{}})
	if err != nil {
		t.Fatal(err)
	}
	if c.User != "root" {
		t.Errorf("User = %q, want root", c.User)
	}
}

func TestConfigFile(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".mytop", `
# comment line
user = monitor
pass=synthetic-test-value
host=db.example.test
port=3307
db=shop
delay=2
idle=0
socket=
unknownkey=ignored
`, 0o600)
	var stderr bytes.Buffer
	c, err := Load(nil, Sources{Env: env(nil), Home: home, Stderr: &stderr})
	if err != nil {
		t.Fatal(err)
	}
	if c.User != "monitor" || c.Password != "synthetic-test-value" || c.Host != "db.example.test" ||
		c.Port != 3307 || c.Database != "shop" || c.Delay != 2*time.Second || !c.HideIdle {
		t.Errorf("config file not applied: %+v", c)
	}
	if stderr.Len() != 0 {
		t.Errorf("no warning expected for a 0600 file, got: %s", stderr.String())
	}
}

func TestConfigFilePermissionWarning(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".mytop", "pass=synthetic-test-value\n", 0o644)
	var stderr bytes.Buffer
	if _, err := Load(nil, Sources{Env: env(nil), Home: home, Stderr: &stderr}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stderr.String(), "chmod 600") {
		t.Errorf("expected a permissions warning, got %q", stderr.String())
	}
	if strings.Contains(stderr.String(), "synthetic-test-value") {
		t.Error("the warning must not print the password")
	}
}

func TestPrecedenceFlagsOverEnvOverFile(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".mytop", "user=fileuser\npass=from-file\nhost=filehost\nport=3307\n", 0o600)
	c, err := Load(
		[]string{"-u", "flaguser", "--port", "3308"},
		Sources{Env: env(map[string]string{"MYSQL_PWD": "from-env"}), Home: home, Stderr: &bytes.Buffer{}},
	)
	if err != nil {
		t.Fatal(err)
	}
	if c.User != "flaguser" || c.Port != 3308 {
		t.Errorf("flags should override the file: %+v", c)
	}
	if c.Host != "filehost" {
		t.Errorf("file value should survive when no flag is given: %+v", c)
	}
	if c.Password != "from-env" {
		t.Errorf("MYSQL_PWD should override the file password, got %q", c.Password)
	}
}

func TestFlags(t *testing.T) {
	c, err := Load(
		[]string{"-h", "db1", "-P", "3310", "-S", "/run/mysqld.sock", "-d", "shop", "-s", "1.5", "-i", "-p", "-b", "--tls", "skip-verify"},
		Sources{Env: env(nil), Home: t.TempDir(), Stderr: &bytes.Buffer{}},
	)
	if err != nil {
		t.Fatal(err)
	}
	if c.Host != "db1" || c.Port != 3310 || c.Socket != "/run/mysqld.sock" || c.Database != "shop" ||
		c.Delay != 1500*time.Millisecond || !c.HideIdle || !c.PromptPassword || !c.Batch || c.TLS != "skip-verify" {
		t.Errorf("flags not applied: %+v", c)
	}
}

func TestExplicitConfigPath(t *testing.T) {
	dir := t.TempDir()
	path := writeFile(t, dir, "custom.conf", "user=custom\n", 0o600)
	c, err := Load([]string{"--config", path}, Sources{Env: env(nil), Home: t.TempDir(), Stderr: &bytes.Buffer{}})
	if err != nil {
		t.Fatal(err)
	}
	if c.User != "custom" {
		t.Errorf("User = %q", c.User)
	}
	_, err = Load([]string{"--config", filepath.Join(dir, "missing.conf")}, Sources{Env: env(nil), Home: dir, Stderr: &bytes.Buffer{}})
	if err == nil {
		t.Error("a missing explicit config file should be an error")
	}
}

func TestValidation(t *testing.T) {
	bad := [][]string{
		{"-s", "0.5"},          // refresh faster than once a second
		{"-P", "0"},            // invalid port
		{"-P", "70000"},        // invalid port
		{"--tls", "sometimes"}, // unknown TLS mode
		{"--no-such-flag"},
	}
	for _, args := range bad {
		if _, err := Load(args, Sources{Env: env(nil), Home: t.TempDir(), Stderr: &bytes.Buffer{}}); err == nil {
			t.Errorf("Load(%v) expected an error", args)
		}
	}
}

func TestBadFileValues(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".mytop", "port=abc\n", 0o600)
	if _, err := Load(nil, Sources{Env: env(nil), Home: home, Stderr: &bytes.Buffer{}}); err == nil {
		t.Error("a non-numeric port in the config file should be an error")
	}
}

func TestViewOnly(t *testing.T) {
	load := func(args []string, file string) (Config, error) {
		home := t.TempDir()
		if file != "" {
			writeFile(t, home, ".mytop", file, 0o600)
		}
		return Load(args, Sources{Env: env(nil), Home: home, Stderr: &bytes.Buffer{}})
	}
	if c, err := load(nil, ""); err != nil || c.ViewOnly {
		t.Errorf("view-only should be off by default: %+v, %v", c, err)
	}
	if c, err := load([]string{"--view-only"}, ""); err != nil || !c.ViewOnly {
		t.Errorf("--view-only not applied: %+v, %v", c, err)
	}
	for _, on := range []string{"1", "true", "yes", "on", "TRUE"} {
		if c, err := load(nil, "view-only="+on+"\n"); err != nil || !c.ViewOnly {
			t.Errorf("view-only=%s not applied: %+v, %v", on, c, err)
		}
	}
	for _, off := range []string{"0", "false", "no", "off"} {
		if c, err := load(nil, "view-only="+off+"\n"); err != nil || c.ViewOnly {
			t.Errorf("view-only=%s should be off: %+v, %v", off, c, err)
		}
	}
	// A safety switch must not be silently ignored because of a typo.
	if _, err := load(nil, "view-only=enabled\n"); err == nil {
		t.Error("an unknown view-only value should be an error")
	}
	// The file setting applies when the flag is not given.
	if c, err := load([]string{"-i"}, "view-only=1\n"); err != nil || !c.ViewOnly {
		t.Errorf("file setting lost: %+v, %v", c, err)
	}
}
