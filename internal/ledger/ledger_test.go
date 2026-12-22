package ledger

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lucianodias-eng-suncode/epoch-ledger-guard/internal/canon"
)

var ctx = context.Background()

func open(t testing.TB) *Ledger {
	t.Helper()
	name := "guard ledger?#.db" // hostile characters for the database URI
	if runtime.GOOS == "windows" {
		name = "guard ledger#%.db" // Windows does not allow "?" in file names
	}
	l, err := Open(filepath.Join(t.TempDir(), name))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l
}

func op(t testing.TB, key string, epoch int64, body string) Op {
	t.Helper()
	d, err := canon.Parse([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	return Op{Tenant: "t", Key: key, Route: "r", Aggregate: "a", Epoch: epoch, PayloadHash: d.Hash, Body: d.Canonical, Shape: d.Shape}
}

func export(t *testing.T, l *Ledger) string {
	t.Helper()
	var b bytes.Buffer
	if err := l.Export(ctx, &b); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestAdmitDuplicateConflictAndFence(t *testing.T) {
	l := open(t)
	if _, created, err := l.Admit(ctx, op(t, "k1", 5, `{"v":1}`)); err != nil || !created {
		t.Fatal(created, err)
	}
	if _, created, err := l.Admit(ctx, op(t, "k1", 5, `{"v":1}`)); err != nil || created {
		t.Fatal("duplicate was created again", err)
	}
	if _, _, err := l.Admit(ctx, op(t, "k1", 5, `{"v":2}`)); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if _, _, err := l.Admit(ctx, op(t, "k2", 4, `{"v":1}`)); !errors.Is(err, ErrFenced) {
		t.Fatal(err)
	}
	if _, err := l.Get(ctx, "t", "k2"); !errors.Is(err, ErrNotFound) {
		t.Fatal("a fenced request was stored", err)
	}
}

func TestNewerEpochSupersedes(t *testing.T) {
	l := open(t)
	_, _, _ = l.Admit(ctx, op(t, "old", 1, `{"v":1}`))
	_, _, _ = l.Admit(ctx, op(t, "new", 2, `{"v":1}`))
	o, ok, err := l.Claim(ctx, "t", "old", Pending)
	if err != nil || ok || o.State != Superseded {
		t.Fatal(o.State, ok, err)
	}
	if o, _ := l.Get(ctx, "t", "old"); o.Body != nil {
		t.Fatal("payload kept after a final state")
	}
}

func TestClaimIsExclusive(t *testing.T) {
	l := open(t)
	_, _, _ = l.Admit(ctx, op(t, "k", 1, `{}`))
	var wg sync.WaitGroup
	var mu sync.Mutex
	won := 0
	for range 40 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, ok, err := l.Claim(ctx, "t", "k", Pending); err != nil {
				t.Error(err)
			} else if ok {
				mu.Lock()
				won++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if won != 1 {
		t.Fatalf("%d claims won", won)
	}
}

func TestFinalStatesAreNeverOverwritten(t *testing.T) {
	l := open(t)
	_, _, _ = l.Admit(ctx, op(t, "k", 1, `{}`))
	_, _, _ = l.Claim(ctx, "t", "k", Pending)
	if _, err := l.Settle(ctx, "t", "k", Completed, 200, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	if o, err := l.Settle(ctx, "t", "k", Failed, 400, "", time.Now()); err != nil || o.State != Completed {
		t.Fatal(o.State, err)
	}
}

func TestOperatorDecisionNeedsTheExpectedState(t *testing.T) {
	l := open(t)
	_, _, _ = l.Admit(ctx, op(t, "k", 1, `{}`))
	_, _, _ = l.Claim(ctx, "t", "k", Pending)
	if err := l.Decide(ctx, "t", "k", Uncertain, Completed); err == nil {
		t.Fatal("decided an operation that is being sent")
	}
	if o, _ := l.Get(ctx, "t", "k"); o.State != InFlight {
		t.Fatal(o.State)
	}
}

func TestRecover(t *testing.T) {
	l := open(t)
	_, _, _ = l.Admit(ctx, op(t, "k", 1, `{}`))
	_, _, _ = l.Claim(ctx, "t", "k", Pending)
	if n, err := l.Recover(ctx, time.Hour); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if due, _ := l.Due(ctx); len(due) != 0 {
		t.Fatal("looked at before the grace period")
	}
	l.Now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	if due, _ := l.Due(ctx); len(due) != 1 || due[0].State != Uncertain {
		t.Fatal(due)
	}
}

func TestDriftQuarantineApproveAndBoundedReport(t *testing.T) {
	l := open(t)
	var a, b []string
	for i := range 500 {
		a = append(a, fmt.Sprintf(`"%s%d":1`, strings.Repeat("é", 150), i))
		b = append(b, fmt.Sprintf(`"%s%d":"x"`, strings.Repeat("é", 150), i))
	}
	_, _, _ = l.Admit(ctx, op(t, "k1", 1, "{"+strings.Join(a, ",")+"}"))
	o, _, err := l.Admit(ctx, op(t, "k2", 1, "{"+strings.Join(b, ",")+"}"))
	if err != nil || o.State != Quarantined || len(o.Note) > 5000 {
		t.Fatal(o.State, len(o.Note), err)
	}
	if _, _, err := Verify(strings.NewReader(export(t, l))); err != nil {
		t.Fatal(err)
	}
	if err := l.Approve(ctx, "t", "k2"); err != nil {
		t.Fatal(err)
	}
	if err := l.Approve(ctx, "t", "k2"); err == nil {
		t.Fatal("approved twice")
	}
}

func TestLogIsAppendOnlyAndTamperEvident(t *testing.T) {
	l := open(t)
	for i := range 4 {
		_, _, _ = l.Admit(ctx, op(t, fmt.Sprint("k", i), 1, `{}`))
	}
	if _, err := l.db.Exec(`UPDATE events SET type='x'`); err == nil {
		t.Fatal("update allowed")
	}
	if _, err := l.db.Exec(`DELETE FROM events`); err == nil {
		t.Fatal("delete allowed")
	}
	good := export(t, l)
	_, head, err := Verify(strings.NewReader(good))
	if _, want, _ := l.Head(ctx); err != nil || head != want {
		t.Fatal(head, err)
	}
	lines := strings.SplitAfter(strings.TrimSuffix(good, "\n"), "\n")
	bad := map[string]string{
		"changed value":   strings.Replace(good, `"key":"k1"`, `"key":"k9"`, 1),
		"removed line":    lines[0] + lines[2] + lines[3],
		"reordered":       lines[1] + lines[0] + lines[2] + lines[3],
		"duplicate field": strings.Replace(good, `"seq":1,`, `"seq":1,"seq":1,`, 1),
		"extra field":     strings.Replace(good, `"seq":1,`, `"seq":1,"admin":true,`, 1),
		"field case":      strings.Replace(good, `"key":`, `"Key":`, 1),
		"not json":        good + "oops\n",
	}
	for name, s := range bad {
		if _, _, err := Verify(strings.NewReader(s)); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	// A cut tail keeps a consistent chain: only an outside copy of the head shows it.
	if _, short, err := Verify(strings.NewReader(lines[0])); err != nil || short == head {
		t.Fatal(short, err)
	}
}

func TestOnlyOneDaemonPerLedger(t *testing.T) {
	path := filepath.Join(t.TempDir(), "g.db")
	unlock, err := Lock(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Lock(path); err == nil {
		t.Fatal("second daemon got the lock")
	}
	unlock()
	again, err := Lock(path)
	if err != nil {
		t.Fatal(err)
	}
	again()
}

func BenchmarkAdmit(b *testing.B) {
	l := open(b)
	for i := range b.N {
		if _, _, err := l.Admit(ctx, op(b, fmt.Sprint("k", i), 1, `{"v":1}`)); err != nil {
			b.Fatal(err)
		}
	}
}

// The web verifier is tested against this very file.
func TestPublishedSampleLog(t *testing.T) {
	f, err := os.Open("../../testdata/sample-log.ndjson")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if n, _, err := Verify(f); err != nil || n == 0 {
		t.Fatal(n, err)
	}
}
