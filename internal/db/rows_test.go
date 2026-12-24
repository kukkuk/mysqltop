package db

import (
	"crypto/tls"
	"strings"
	"testing"

	"mysqltop/internal/proc"
)

func TestThreadFromRow(t *testing.T) {
	// Keys are lower-cased column names; NULL columns are absent.
	got := threadFromRow(map[string]string{
		"id": "42", "user": "app", "host": "web-1:5001", "db": "shop",
		"command": "Query", "time": "12", "state": "Sending data", "info": "SELECT\n  1\tFROM dual",
	})
	want := proc.Thread{
		ID: 42, User: "app", Host: "web-1:5001", DB: "shop",
		Command: "Query", Time: 12, State: "Sending data", Info: "SELECT\n  1\tFROM dual",
	}
	if got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}

	sparse := threadFromRow(map[string]string{"id": "7", "command": "Sleep"})
	if sparse.ID != 7 || sparse.Command != "Sleep" || sparse.Time != 0 || sparse.DB != "" {
		t.Errorf("sparse row parsed as %+v", sparse)
	}
}

func TestWithoutOwnProcesslistQuery(t *testing.T) {
	// SHOW PROCESSLIST cannot filter, so our own row is recognised by its statement.
	in := []proc.Thread{
		{ID: 1, Command: "Query", Info: "SELECT 1"},
		{ID: 2, Command: "Query", Info: "SHOW PROCESSLIST"},
		{ID: 3, Command: "Sleep"},
		{ID: 4, Command: "Query", Info: "show full processlist"},
	}
	got := withoutOwnProcesslistQuery(in)
	if len(got) != 2 || got[0].ID != 1 || got[1].ID != 3 {
		t.Errorf("got %+v, want threads 1 and 3", got)
	}
}

func TestMaybeTruncated(t *testing.T) {
	// performance_schema keeps at most 1024 bytes of a statement, and may cut
	// a few bytes earlier to avoid splitting a multi-byte character.
	cases := map[int]bool{0: false, 200: false, 1019: false, 1020: true, 1023: true, 1024: true, 1025: false, 5000: false}
	for length, want := range cases {
		if got := MaybeTruncated(strings.Repeat("x", length)); got != want {
			t.Errorf("MaybeTruncated(%d bytes) = %v, want %v", length, got, want)
		}
	}
}

func TestSampleValue(t *testing.T) {
	if n, ok := sampleValue("12345"); !ok || n != 12345 {
		t.Errorf("sampleValue(12345) = %v, %v", n, ok)
	}
	for _, s := range []string{"", "ON", "-1", "1.5"} {
		if _, ok := sampleValue(s); ok {
			t.Errorf("sampleValue(%q) should be rejected", s)
		}
	}
}

func hasSuite(cfg *tls.Config, id uint16) bool {
	for _, s := range cfg.CipherSuites {
		if s == id {
			return true
		}
	}
	return false
}

func TestTLSConfig(t *testing.T) {
	for _, mode := range []string{"", "false", "off"} {
		cfg, fallback, err := tlsConfig(mode)
		if err != nil || cfg != nil || fallback {
			t.Errorf("tlsConfig(%q) = %v, %v, %v; want TLS off", mode, cfg, fallback, err)
		}
	}
	cases := []struct {
		mode               string
		skipVerify, fallbk bool
	}{
		{"preferred", true, true},
		{"skip-verify", true, false},
		{"true", false, false},
	}
	for _, c := range cases {
		cfg, fallback, err := tlsConfig(c.mode)
		if err != nil || cfg == nil {
			t.Fatalf("tlsConfig(%q) = %v, %v", c.mode, cfg, err)
		}
		if cfg.InsecureSkipVerify != c.skipVerify || fallback != c.fallbk {
			t.Errorf("tlsConfig(%q): skipVerify=%v fallback=%v", c.mode, cfg.InsecureSkipVerify, fallback)
		}
		// MySQL 5.7 only offers RSA key exchange, which Go no longer enables by default.
		if !hasSuite(cfg, tls.TLS_RSA_WITH_AES_128_GCM_SHA256) {
			t.Errorf("tlsConfig(%q) is missing the RSA suites MySQL 5.7 needs", c.mode)
		}
		if !hasSuite(cfg, tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256) {
			t.Errorf("tlsConfig(%q) is missing the modern suites", c.mode)
		}
		if cfg.MinVersion != 0 && cfg.MinVersion < tls.VersionTLS12 {
			t.Errorf("tlsConfig(%q) allows TLS below 1.2", c.mode)
		}
	}
	if _, _, err := tlsConfig("sometimes"); err == nil {
		t.Error("unknown TLS mode should be an error")
	}
}
