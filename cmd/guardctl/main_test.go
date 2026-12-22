package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lucianodias-eng-suncode/epoch-ledger-guard/internal/ledger"
)

func TestCommands(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db := filepath.Join(dir, "g.db")
	l, err := ledger.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	op := ledger.Op{Tenant: "t", Key: "k", Route: "r", Aggregate: "a", Epoch: 1, PayloadHash: "h", Body: []byte(`{}`), Shape: map[string]string{"$": "object"}}
	if _, _, err := l.Admit(ctx, op); err != nil {
		t.Fatal(err)
	}
	if _, _, err := l.Claim(ctx, "t", "k", ledger.Pending); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Recover(ctx, 0); err != nil {
		t.Fatal(err)
	}
	_ = l.Close()
	do := func(args ...string) (string, error) {
		var b bytes.Buffer
		err := run(append([]string{"-db", db}, args...), &b)
		return b.String(), err
	}
	if out, err := do("list", "UNCERTAIN"); err != nil || !strings.HasPrefix(out, "t k ") {
		t.Fatal(out, err)
	}
	for _, bad := range [][]string{{}, {"drop", "t", "k"}, {"approve", "t", "k"}, {"resolve", "t", "k", "maybe"}, {"resolve", "t", "no", "applied"}, {"nonsense"}} {
		if _, err := do(bad...); err == nil {
			t.Errorf("%v succeeded", bad)
		}
	}
	if _, err := do("resolve", "t", "k", "applied"); err != nil {
		t.Fatal(err)
	}
	head, _ := do("head")
	out, err := do("export")
	if err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "log.ndjson")
	if err := os.WriteFile(log, []byte(out), 0o600); err != nil {
		t.Fatal(err)
	}
	hash := strings.Fields(head)[1]
	if msg, err := do("verify", log, "-head", hash); err != nil || !strings.HasPrefix(msg, "OK: ") {
		t.Fatal(msg, err)
	}
	if _, err := do("verify", log, "-head", ledger.Genesis); err == nil {
		t.Fatal("wrong head accepted")
	}
	if err := run([]string{"-db", filepath.Join(dir, "missing.db"), "head"}, &bytes.Buffer{}); err == nil {
		t.Fatal("created a ledger by accident")
	}
}
