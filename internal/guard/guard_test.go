package guard

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lucianodias-eng-suncode/epoch-ledger-guard/internal/ledger"
)

var ctx = context.Background()

// downstream counts how many times each key was applied.
type downstream struct {
	mu      sync.Mutex
	got     map[string]int
	status  int  // answer of the mutation; 0 means 200
	cut     bool // apply, then drop the connection without answering
	noProbe bool // the probe answers 500
	follow  int  // requests that reached the redirect target
}

func (d *downstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	switch r.URL.Path {
	case "/probe":
		if d.noProbe {
			w.WriteHeader(500)
			return
		}
		applied := "false"
		if d.got[r.URL.Query().Get("key")] > 0 {
			applied = "true"
		}
		_, _ = io.WriteString(w, `{"applied":`+applied+`}`)
	case "/elsewhere":
		d.follow++
	default:
		_, _ = io.ReadAll(r.Body)
		if d.status == 0 || d.status < 300 {
			d.got[r.Header.Get("Idempotency-Key")]++
		}
		if d.cut {
			c, _, _ := w.(http.Hijacker).Hijack()
			_ = c.Close()
			return
		}
		if d.status == 302 {
			w.Header().Set("Location", "/elsewhere")
		}
		if d.status != 0 {
			w.WriteHeader(d.status)
		}
	}
}

// set changes the behaviour while the server may still be answering.
func (d *downstream) set(change func()) {
	d.mu.Lock()
	defer d.mu.Unlock()
	change()
}

func (d *downstream) count(k string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.got[k]
}

func setup(t *testing.T, probe, idempotent bool) (*Guard, *downstream) {
	t.Helper()
	d := &downstream{got: map[string]int{}}
	srv := httptest.NewServer(d)
	t.Cleanup(srv.Close)
	l, err := ledger.Open(filepath.Join(t.TempDir(), "g.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	route := Route{URL: srv.URL + "/apply", Idempotent: idempotent}
	if probe {
		route.ProbeURL = srv.URL + "/probe"
	}
	g := New(l, map[string]Route{"r": route}, 5*time.Second)
	g.Backoff = 0
	return g, d
}

func req(key string, epoch int64) Request {
	return Request{Route: "r", Tenant: "t", Aggregate: "a", Key: key, Epoch: epoch, Body: []byte(`{"v":1}`)}
}

func later(g *Guard) {
	at := time.Now().Add(24 * time.Hour)
	g.Ledger.Now = func() time.Time { return at }
}

func state(t *testing.T, g *Guard, key string) string {
	t.Helper()
	o, err := g.Ledger.Get(ctx, "t", key)
	if err != nil {
		t.Fatal(err)
	}
	return o.State
}

func TestCompletedAndDuplicateSentOnce(t *testing.T) {
	g, d := setup(t, true, false)
	for range 3 {
		o, err := g.Submit(ctx, req("k", 1))
		if err != nil || o.State != ledger.Completed {
			t.Fatal(o.State, err)
		}
	}
	if d.count("k") != 1 {
		t.Fatal(d.count("k"))
	}
}

func TestInvalidNeverReachesTheLedger(t *testing.T) {
	g, d := setup(t, true, false)
	bad := []Request{req("has space", 1), req("a\nb", 1), req("", 1), req(strings.Repeat("k", 129), 1),
		req("k", -1), req("k", MaxEpoch+1)}
	unknown, body := req("k", 1), req("k", 1)
	unknown.Route, body.Body = "nope", []byte(`{`)
	for _, r := range append(bad, unknown, body) {
		if _, err := g.Submit(ctx, r); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: %v", r, err)
		}
	}
	if seq, _, _ := g.Ledger.Head(ctx); seq != 0 || d.count("k") != 0 {
		t.Fatal("something was recorded or sent")
	}
}

func TestStaleEpochIsNotSent(t *testing.T) {
	g, d := setup(t, true, false)
	_, _ = g.Submit(ctx, req("new", 9))
	if _, err := g.Submit(ctx, req("old", 8)); !errors.Is(err, ledger.ErrFenced) || d.count("old") != 0 {
		t.Fatal(err, d.count("old"))
	}
}

// The lost answer: applied downstream, caller never heard. It must not be sent
// twice, whatever the probe situation.
func TestLostAnswerIsNotReplayed(t *testing.T) {
	for name, probe := range map[string]bool{"with probe": true, "without probe": false} {
		t.Run(name, func(t *testing.T) {
			g, d := setup(t, probe, false)
			d.set(func() { d.cut = true })
			o, err := g.Submit(ctx, req("k", 1))
			if err != nil || o.State != ledger.Uncertain {
				t.Fatal(o.State, err)
			}
			d.set(func() { d.cut = false })
			later(g)
			for range 5 {
				if err := g.Reconcile(ctx); err != nil {
					t.Fatal(err)
				}
			}
			want := ledger.Uncertain
			if probe {
				want = ledger.Completed
			}
			if got := state(t, g, "k"); got != want || d.count("k") != 1 {
				t.Fatal(got, d.count("k"))
			}
		})
	}
}

func TestNotAppliedIsSentAgain(t *testing.T) {
	g, d := setup(t, true, false)
	d.set(func() { d.status = 503 })
	_, _ = g.Submit(ctx, req("k", 1))
	d.set(func() { d.status = 0 })
	later(g)
	if err := g.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if state(t, g, "k") != ledger.Completed || d.count("k") != 1 {
		t.Fatal(state(t, g, "k"), d.count("k"))
	}
}

func TestUntrustedProbeNeverResends(t *testing.T) {
	g, d := setup(t, true, true)
	d.set(func() { d.cut = true })
	_, _ = g.Submit(ctx, req("k", 1))
	d.set(func() { d.cut, d.noProbe = false, true })
	later(g)
	_ = g.Reconcile(ctx)
	if state(t, g, "k") != ledger.Uncertain || d.count("k") != 1 {
		t.Fatal(state(t, g, "k"), d.count("k"))
	}
}

func TestIdempotentWithoutProbeIsResent(t *testing.T) {
	g, d := setup(t, false, true)
	d.set(func() { d.cut = true })
	_, _ = g.Submit(ctx, req("k", 1))
	d.set(func() { d.cut = false })
	later(g)
	_ = g.Reconcile(ctx)
	if state(t, g, "k") != ledger.Completed || d.count("k") != 2 {
		t.Fatal(state(t, g, "k"), d.count("k"))
	}
}

func TestStatusCodes(t *testing.T) {
	for status, want := range map[int]string{201: ledger.Completed, 400: ledger.Failed, 422: ledger.Failed,
		408: ledger.Uncertain, 409: ledger.Uncertain, 429: ledger.Uncertain, 500: ledger.Uncertain, 302: ledger.Uncertain} {
		g, d := setup(t, false, false)
		d.set(func() { d.status = status })
		o, err := g.Submit(ctx, req("k", 1))
		if err != nil || o.State != want || d.follow != 0 {
			t.Errorf("%d: %s (followed %d) %v", status, o.State, d.follow, err)
		}
	}
}

func TestUnreachableDownstreamStaysPendingThenDelivers(t *testing.T) {
	g, d := setup(t, false, false)
	good := g.Routes["r"]
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dead := "http://" + free.Addr().String()
	_ = free.Close()
	g.Routes["r"] = Route{URL: dead}
	o, err := g.Submit(ctx, req("k", 1))
	if err != nil || o.State != ledger.Pending {
		t.Fatal(o.State, err)
	}
	g.Routes["r"] = good
	later(g)
	_ = g.Reconcile(ctx)
	if state(t, g, "k") != ledger.Completed || d.count("k") != 1 {
		t.Fatal(state(t, g, "k"), d.count("k"))
	}
}

// Go's transport re-sends requests carrying Idempotency-Key when a kept-alive
// connection breaks. Here the server serves one request per connection, reads
// the second one and hangs up: the second must arrive exactly once.
func TestTransportDoesNotReplayOnAReusedConnection(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	var mu sync.Mutex
	seen := map[string]int{}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }()
				buf := make([]byte, 1<<14)
				for i := 0; ; i++ {
					n, err := c.Read(buf)
					if err != nil {
						return
					}
					head := string(buf[:n])
					_, rest, _ := strings.Cut(head, "Idempotency-Key: ")
					key, _, _ := strings.Cut(rest, "\r\n")
					mu.Lock()
					seen[key]++
					mu.Unlock()
					if i > 0 {
						return
					}
					_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n")
				}
			}()
		}
	}()
	g, _ := setup(t, false, false)
	g.Routes["r"] = Route{URL: "http://" + ln.Addr().String()}
	_, _ = g.Submit(ctx, req("first", 1))
	o, err := g.Submit(ctx, req("second", 1))
	time.Sleep(200 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if err != nil || o.State != ledger.Uncertain || seen["second"] != 1 {
		t.Fatal(o.State, seen, err)
	}
}

func TestCallerHangingUpDoesNotLoseTheOutcome(t *testing.T) {
	g, d := setup(t, false, false)
	c, cancel := context.WithCancel(ctx)
	g.Hook = func(p string) {
		if p == "claimed" {
			cancel()
		}
	}
	o, err := g.Submit(c, req("k", 1))
	if err != nil || o.State != ledger.Completed || d.count("k") != 1 {
		t.Fatal(o.State, err)
	}
}

func TestConcurrentSubmitsOfOneKey(t *testing.T) {
	g, d := setup(t, true, false)
	var wg sync.WaitGroup
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := g.Submit(ctx, req("k", 1)); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Add(1)
	go func() { defer wg.Done(); _ = g.Reconcile(ctx) }()
	wg.Wait()
	if d.count("k") != 1 {
		t.Fatal(d.count("k"))
	}
}

func TestOnlyWebURLsAreCalled(t *testing.T) {
	for _, u := range []string{"http://127.0.0.1:9000/pay", "https://pay.example/v1?x=1"} {
		if !webURL.MatchString(u) {
			t.Errorf("%q refused", u)
		}
	}
	for _, u := range []string{"", "file:///etc/passwd", "ftp://example/x", "http://a b", "http://a\r\nHost: x"} {
		if webURL.MatchString(u) {
			t.Errorf("%q accepted", u)
		}
	}
}
