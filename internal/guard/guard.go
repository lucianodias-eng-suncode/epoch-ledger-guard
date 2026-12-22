// Package guard sends admitted operations downstream and reconciles the ones
// whose outcome is unknown. The rule that matters: an operation whose outcome is
// unknown is never sent again until the downstream says it did not apply it, or
// the route declares that the downstream is idempotent.
package guard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"sync"
	"time"

	"github.com/lucianodias-eng-suncode/epoch-ledger-guard/internal/canon"
	"github.com/lucianodias-eng-suncode/epoch-ledger-guard/internal/ledger"
)

// Route is one downstream. URLs come only from the operator's configuration.
type Route struct {
	URL        string `json:"url"`
	ProbeURL   string `json:"probe_url,omitempty"`
	Idempotent bool   `json:"idempotent,omitempty"`
	// AuthEnv names an environment variable whose value is sent as the
	// Authorization header, so that no secret lives in the file.
	AuthEnv string `json:"auth_env,omitempty"`
}

// MaxEpoch is the largest integer every JSON reader keeps exactly (2^53-1).
const MaxEpoch = 1<<53 - 1

// Request is one mutation to protect.
type Request struct {
	Route, Tenant, Aggregate, Key string
	Epoch                         int64
	Body                          []byte
}

// ErrInvalid marks a request that is refused before it reaches the ledger.
var ErrInvalid = errors.New("invalid request")

// Guard is safe for concurrent use.
type Guard struct {
	Ledger  *ledger.Ledger
	Routes  map[string]Route
	Client  *http.Client
	Backoff time.Duration

	// Hook, when set, is called at named points; tests use it to crash there.
	Hook func(point string)

	mu sync.Mutex // serialises reconciliation passes
}

// New returns a guard with a client that never follows redirects.
func New(l *ledger.Ledger, routes map[string]Route, timeout time.Duration) *Guard {
	return &Guard{Ledger: l, Routes: routes, Backoff: 2 * time.Second, Client: &http.Client{
		Timeout:       timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// ValidID accepts 1 to 128 characters of A-Z a-z 0-9 . _ : -
func ValidID(s string) bool {
	if len(s) == 0 || len(s) > 128 {
		return false
	}
	for _, c := range []byte(s) {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '.', c == '_', c == ':', c == '-':
		default:
			return false
		}
	}
	return true
}

func (g *Guard) hook(p string) {
	if g.Hook != nil {
		g.Hook(p)
	}
}

// Submit admits a request and, if it is new, sends it once.
func (g *Guard) Submit(ctx context.Context, r Request) (ledger.Op, error) {
	if _, ok := g.Routes[r.Route]; !ok {
		return ledger.Op{}, fmt.Errorf("%w: unknown route", ErrInvalid)
	}
	for name, v := range map[string]string{"tenant": r.Tenant, "aggregate": r.Aggregate, "idempotency key": r.Key} {
		if !ValidID(v) {
			return ledger.Op{}, fmt.Errorf("%w: %s must be 1-128 characters of A-Z a-z 0-9 . _ : -", ErrInvalid, name)
		}
	}
	if r.Epoch < 0 || r.Epoch > MaxEpoch {
		return ledger.Op{}, fmt.Errorf("%w: fencing epoch must be between 0 and %d", ErrInvalid, int64(MaxEpoch))
	}
	doc, err := canon.Parse(r.Body)
	if err != nil {
		return ledger.Op{}, fmt.Errorf("%w: %s", ErrInvalid, err)
	}
	op, created, err := g.Ledger.Admit(ctx, ledger.Op{Tenant: r.Tenant, Key: r.Key, Route: r.Route,
		Aggregate: r.Aggregate, Epoch: r.Epoch, PayloadHash: doc.Hash, Body: doc.Canonical, Shape: doc.Shape})
	if err != nil || !created || op.State != ledger.Pending {
		return op, err
	}
	g.hook("admitted")
	// The caller may hang up; the attempt and its record must still finish.
	return g.dispatch(context.WithoutCancel(ctx), op, ledger.Pending)
}

func (g *Guard) dispatch(ctx context.Context, o ledger.Op, from string) (ledger.Op, error) {
	route := g.Routes[o.Route]
	op, ok, err := g.Ledger.Claim(ctx, o.Tenant, o.Key, from)
	if err != nil || !ok {
		return op, err
	}
	g.hook("claimed")
	state, status, note := g.send(ctx, route, op)
	g.hook("sent")
	return g.Ledger.Settle(ctx, op.Tenant, op.Key, state, status, note, g.Ledger.Now().Add(g.delay(op.Attempts)))
}

func (g *Guard) delay(attempts int) time.Duration {
	return g.Backoff << min(max(attempts-1, 0), 8)
}

// webURL accepts only absolute http(s) addresses without spaces or control characters.
var webURL = regexp.MustCompile(`^https?://[^\s\x00-\x1f\x7f]+$`)

func (g *Guard) send(ctx context.Context, route Route, o ledger.Op) (state string, status int, note string) {
	if !webURL.MatchString(route.URL) {
		return ledger.Failed, 0, "bad route URL"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, route.URL, bytes.NewReader(o.Body))
	if err != nil {
		return ledger.Failed, 0, "bad route URL"
	}
	// Go's transport silently re-sends a request that carries Idempotency-Key when
	// a reused connection breaks. That replay is exactly what this program exists
	// to prevent; without GetBody it cannot happen.
	req.GetBody = nil
	authorize(req, route)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", o.Key)
	req.Header.Set("X-Tenant-Id", o.Tenant)
	req.Header.Set("X-Aggregate-Id", o.Aggregate)
	req.Header.Set("X-Fencing-Epoch", strconv.FormatInt(o.Epoch, 10))
	res, err := g.Client.Do(req)
	if err != nil {
		var op *net.OpError
		if errors.As(err, &op) && op.Op == "dial" {
			return ledger.Pending, 0, "not sent: downstream unreachable"
		}
		return ledger.Uncertain, 0, "no response"
	}
	defer func() { _ = res.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20))
	c := res.StatusCode
	switch {
	case c >= 200 && c < 300:
		return ledger.Completed, c, ""
	case c >= 400 && c < 500 && c != 408 && c != 409 && c != 425 && c != 429:
		return ledger.Failed, c, "refused by downstream"
	default:
		return ledger.Uncertain, c, "outcome unknown"
	}
}

func authorize(req *http.Request, route Route) {
	if v := os.Getenv(route.AuthEnv); route.AuthEnv != "" && v != "" {
		req.Header.Set("Authorization", v)
	}
}

// probe asks the downstream whether it applied a key. known is false when the
// answer cannot be trusted.
func (g *Guard) probe(ctx context.Context, route Route, o ledger.Op) (applied, known bool) {
	u, err := url.Parse(route.ProbeURL)
	if err != nil {
		return false, false
	}
	q := u.Query()
	q.Set("key", o.Key)
	q.Set("tenant", o.Tenant)
	u.RawQuery = q.Encode()
	target := u.String()
	if !webURL.MatchString(target) {
		return false, false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return false, false
	}
	authorize(req, route)
	res, err := g.Client.Do(req)
	if err != nil {
		return false, false
	}
	defer func() { _ = res.Body.Close() }()
	var a struct {
		Applied *bool `json:"applied"`
	}
	if res.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(res.Body, 1<<16)).Decode(&a) != nil || a.Applied == nil {
		return false, false
	}
	return *a.Applied, true
}

// Reconcile looks once at every due operation.
func (g *Guard) Reconcile(ctx context.Context) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	due, err := g.Ledger.Due(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, o := range due {
		route, ok := g.Routes[o.Route]
		later := g.Ledger.Now().Add(g.delay(max(o.Attempts, 4)))
		if !ok {
			errs = append(errs, g.Ledger.Defer(ctx, o.Tenant, o.Key, later))
			continue
		}
		// Stopping the daemon must not cut an attempt in half.
		send := context.WithoutCancel(ctx)
		if o.State == ledger.Pending {
			// A young PENDING belongs to a Submit that is still running; Claim
			// makes sure only one of us sends it.
			_, err = g.dispatch(send, o, ledger.Pending)
			errs = append(errs, err)
			continue
		}
		applied, known := false, false
		if route.ProbeURL != "" {
			applied, known = g.probe(ctx, route, o)
		}
		switch {
		case known && applied:
			_, err = g.Ledger.Settle(ctx, o.Tenant, o.Key, ledger.Completed, 200, "confirmed by probe", g.Ledger.Now())
		case known, route.ProbeURL == "" && route.Idempotent:
			_, err = g.dispatch(send, o, ledger.Uncertain)
		default:
			// No trustworthy answer: wait. Resending could apply it twice.
			err = g.Ledger.Defer(ctx, o.Tenant, o.Key, later)
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}
