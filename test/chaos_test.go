// Package chaos_test kills the real daemon again and again while requests flow
// through a faulty downstream, then checks that nothing was applied twice.
package chaos_test

import (
	"bytes"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lucianodias-eng-suncode/epoch-ledger-guard/internal/ledger"
)

type world struct {
	mu      sync.Mutex
	rnd     *rand.Rand
	applied map[string]int
	calm    bool
}

func (w *world) roll() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.calm {
		return 100
	}
	return w.rnd.IntN(100)
}

func (w *world) apply(key string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.applied[key]++
}

func drop(rw http.ResponseWriter) {
	c, _, err := rw.(http.Hijacker).Hijack()
	if err == nil {
		_ = c.Close()
	}
}

func (w *world) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/probe" {
		if w.roll() < 10 {
			rw.WriteHeader(500)
			return
		}
		w.mu.Lock()
		n := w.applied[r.URL.Query().Get("key")]
		w.mu.Unlock()
		_, _ = fmt.Fprintf(rw, `{"applied":%t}`, n > 0)
		return
	}
	_, _ = io.ReadAll(r.Body)
	key := r.Header.Get("Idempotency-Key")
	switch n := w.roll(); {
	case n < 12: // lost before being applied
		drop(rw)
	case n < 24: // applied, answer lost
		w.apply(key)
		drop(rw)
	case n < 34: // refused for now, not applied
		rw.WriteHeader(503)
	case n < 50: // applied, slow answer
		w.apply(key)
		time.Sleep(time.Duration(5*(n-33)) * time.Millisecond)
	default:
		w.apply(key)
	}
}

func build(t *testing.T, dir, name string) string {
	t.Helper()
	bin := filepath.Join(dir, name)
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	out, err := exec.Command("go", "build", "-o", bin, "../cmd/"+name).CombinedOutput()
	if err != nil {
		t.Fatalf("build %s: %v\n%s", name, err, out)
	}
	return bin
}

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	return l.Addr().String()
}

type daemon struct {
	bin, dir string
	cmd      *exec.Cmd
	log      bytes.Buffer
}

func (d *daemon) start(t *testing.T) {
	t.Helper()
	d.cmd = exec.Command(d.bin, "-config", "guard.json")
	d.cmd.Dir, d.cmd.Stdout, d.cmd.Stderr = d.dir, &d.log, &d.log
	d.cmd.Env = append(os.Environ(), "GUARD_API_TOKEN=", "GUARD_WEBHOOK_SECRET=")
	if err := d.cmd.Start(); err != nil {
		t.Fatal(err)
	}
}

func (d *daemon) kill() {
	_ = d.cmd.Process.Kill() // SIGKILL: no chance to clean up
	_ = d.cmd.Wait()
}

func setup(t *testing.T, w *world) (*daemon, string) {
	t.Helper()
	down := httptest.NewServer(w)
	t.Cleanup(down.Close)
	dir := t.TempDir()
	addr := freeAddr(t)
	cfg := fmt.Sprintf(`{"listen":%q,"db":"guard.db","timeout":"1s","backoff":"50ms",
	"routes":{"pay":{"url":"%s/apply","probe_url":"%s/probe"}}}`, addr, down.URL, down.URL)
	if err := os.WriteFile(filepath.Join(dir, "guard.json"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return &daemon{bin: build(t, dir, "guardd"), dir: dir}, "http://" + addr
}

func submit(c *http.Client, base, key string) (int, error) {
	req, _ := http.NewRequest(http.MethodPost, base+"/v1/ops/pay", strings.NewReader(`{"cents":100}`))
	req.Header.Set("X-Tenant-Id", "t")
	req.Header.Set("X-Aggregate-Id", key)
	req.Header.Set("Idempotency-Key", key)
	req.Header.Set("X-Fencing-Epoch", "1")
	res, err := c.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = res.Body.Close() }()
	_, _ = io.Copy(io.Discard, res.Body)
	return res.StatusCode, nil
}

func seed(t *testing.T) uint64 {
	if s := os.Getenv("CHAOS_SEED"); s != "" {
		n, err := strconv.ParseUint(s, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	return 1
}

func TestKillNineNeverAppliesTwice(t *testing.T) {
	s := seed(t)
	t.Logf("seed %d (set CHAOS_SEED to change it)", s)
	w := &world{rnd: rand.New(rand.NewPCG(s, s)), applied: map[string]int{}}
	d, base := setup(t, w)
	d.start(t)
	defer func() { d.kill() }()

	const total, workers = 600, 8
	keys := make(chan string)
	var wg sync.WaitGroup
	client := &http.Client{Timeout: 3 * time.Second}
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for k := range keys {
				// A client that retries until the daemon gives any answer.
				for {
					if _, err := submit(client, base, k); err == nil {
						break
					}
					time.Sleep(20 * time.Millisecond)
				}
				time.Sleep(70 * time.Millisecond)
			}
		}()
	}
	fed := make(chan struct{})
	go func() {
		for i := range total {
			keys <- fmt.Sprintf("op-%03d", i)
		}
		close(keys)
		wg.Wait()
		close(fed)
	}()

	killer := rand.New(rand.NewPCG(s, s+1))
	kills := 0
	for running := true; running; {
		select {
		case <-fed:
			running = false
		case <-time.After(time.Duration(60+killer.IntN(250)) * time.Millisecond):
			d.kill()
			kills++
			d.start(t)
		}
	}

	// The faults stop; everything accepted must now settle.
	w.mu.Lock()
	w.calm = true
	w.mu.Unlock()
	deadline := time.Now().Add(60 * time.Second)
	for i := range total {
		k := fmt.Sprintf("op-%03d", i)
		for {
			code, err := submit(client, base, k)
			if err == nil && code == 200 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s never completed: %d %v\n%s", k, code, err, d.log.String())
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	d.kill()

	w.mu.Lock()
	defer w.mu.Unlock()
	for i := range total {
		if n := w.applied[fmt.Sprintf("op-%03d", i)]; n != 1 {
			t.Errorf("op-%03d applied %d times", i, n)
		}
	}
	l, err := ledger.Open(filepath.Join(d.dir, "guard.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	var out bytes.Buffer
	if err := l.Export(t.Context(), &out); err != nil {
		t.Fatal(err)
	}
	recovered := strings.Count(out.String(), `"type":"RECOVERED_UNCERTAIN"`)
	events, _, err := ledger.Verify(&out)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d operations, %d kill -9, %d recovered in flight, %d events, chain verified", total, kills, recovered, events)
}

// Not a pass/fail bar: it prints what one request costs through the daemon with
// a downstream on the same machine.
func TestLatencyReport(t *testing.T) {
	w := &world{rnd: rand.New(rand.NewPCG(1, 1)), applied: map[string]int{}, calm: true}
	d, base := setup(t, w)
	d.start(t)
	defer d.kill()
	client := &http.Client{Timeout: 3 * time.Second}
	for i := 0; ; i++ {
		if _, err := submit(client, base, "warm"); err == nil {
			break
		} else if i > 200 {
			t.Fatal(err, d.log.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	var all []time.Duration
	for i := range 1000 {
		start := time.Now()
		if code, err := submit(client, base, "lat-"+strconv.Itoa(i)); err != nil || code != 200 {
			t.Fatal(code, err)
		}
		all = append(all, time.Since(start))
	}
	slices.Sort(all)
	t.Logf("1000 sequential requests: p50 %v, p99 %v", all[500], all[990])
}
