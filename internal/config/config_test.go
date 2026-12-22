package config

import (
	"os"
	"path/filepath"
	"testing"
)

func load(t *testing.T, s string) error {
	t.Helper()
	p := filepath.Join(t.TempDir(), "c.json")
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, err := Load(p)
	return err
}

func TestLoad(t *testing.T) {
	if err := load(t, `{"routes":{"pay":{"url":"https://x.example/a","probe_url":"http://127.0.0.1:1/p"}}}`); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{`{}`, `{"routes":{"a b":{"url":"http://x"}}}`, `{"routes":{"a":{}}}`,
		`{"routes":{"a":{"url":"file:///etc/passwd"}}}`, `{"routes":{"a":{"url":"http://x","secret":"s"}}}`,
		`{"timeout":"0s","routes":{"a":{"url":"http://x"}}}`, `{"timeout":"soon","routes":{"a":{"url":"http://x"}}}`,
		`{"backoff":"-1s","routes":{"a":{"url":"http://x"}}}`} {
		if load(t, bad) == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestLoopback(t *testing.T) {
	for addr, want := range map[string]bool{"127.0.0.1:1": true, "[::1]:1": true, "localhost:1": true,
		":1": false, "0.0.0.0:1": false, "evil.example:1": false, "127.0.0.1": false} {
		if Loopback(addr) != want {
			t.Errorf("%s", addr)
		}
	}
}
