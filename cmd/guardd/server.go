package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/lucianodias-eng-suncode/epoch-ledger-guard/internal/config"
	"github.com/lucianodias-eng-suncode/epoch-ledger-guard/internal/guard"
	"github.com/lucianodias-eng-suncode/epoch-ledger-guard/internal/ledger"
)

const maxBody = 1 << 20

type server struct {
	g             *guard.Guard
	token, secret string
	skew          time.Duration
}

func (s *server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, http.StatusOK, map[string]any{"status": "ok"})
	})
	mux.HandleFunc("POST /v1/ops/{route}", func(w http.ResponseWriter, r *http.Request) {
		if s.token != "" && subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+s.token)) != 1 {
			fail(w, http.StatusUnauthorized, "missing or wrong API token")
			return
		}
		body, ok := read(w, r)
		if !ok {
			return
		}
		s.submit(w, r, body)
	})
	mux.HandleFunc("POST /v1/webhooks/{route}", func(w http.ResponseWriter, r *http.Request) {
		if s.secret == "" {
			fail(w, http.StatusNotFound, "webhooks are disabled: set GUARD_WEBHOOK_SECRET")
			return
		}
		body, ok := read(w, r)
		if !ok {
			return
		}
		// The signature covers the routing headers too, so a captured delivery
		// cannot be replayed under another key, tenant or epoch.
		if !Signed(s.secret, r.Header, r.PathValue("route"), body, time.Now(), s.skew) {
			fail(w, http.StatusUnauthorized, "bad or expired signature")
			return
		}
		s.submit(w, r, body)
	})
	if s.token != "" {
		return mux
	}
	// Without a token only localhost may talk to us. Checking Host stops a web
	// page from reaching the daemon through DNS rebinding.
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if _, _, err := net.SplitHostPort(host); err != nil {
			host = net.JoinHostPort(strings.Trim(host, "[]"), "80")
		}
		if !config.Loopback(host) && !strings.HasPrefix(r.URL.Path, "/v1/webhooks/") {
			fail(w, http.StatusMisdirectedRequest, "set GUARD_API_TOKEN to accept this Host")
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// SigningString is what a webhook sender signs.
func SigningString(ts, route string, h http.Header, body []byte) []byte {
	return append([]byte(strings.Join([]string{ts, route, h.Get("X-Tenant-Id"), h.Get("X-Aggregate-Id"),
		h.Get("Idempotency-Key"), h.Get("X-Fencing-Epoch")}, "\n")+"\n"), body...)
}

// Signed checks "X-Guard-Signature: t=<unix>,v1=<hex HMAC-SHA256>".
func Signed(secret string, h http.Header, route string, body []byte, now time.Time, skew time.Duration) bool {
	t, sig, ok := strings.Cut(h.Get("X-Guard-Signature"), ",")
	t, okT := strings.CutPrefix(t, "t=")
	sig, okS := strings.CutPrefix(sig, "v1=")
	if !ok || !okT || !okS {
		return false
	}
	unix, err := strconv.ParseInt(t, 10, 64)
	if err != nil {
		return false
	}
	if d := now.Sub(time.Unix(unix, 0)); d > skew || d < -skew {
		return false
	}
	got, err := hex.DecodeString(sig)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(SigningString(t, route, h, body))
	return hmac.Equal(got, mac.Sum(nil))
}

func read(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		fail(w, http.StatusRequestEntityTooLarge, "body is too large or could not be read")
		return nil, false
	}
	return body, true
}

func (s *server) submit(w http.ResponseWriter, r *http.Request, body []byte) {
	epoch, err := strconv.ParseInt(r.Header.Get("X-Fencing-Epoch"), 10, 64)
	if err != nil {
		fail(w, http.StatusBadRequest, "X-Fencing-Epoch must be an integer")
		return
	}
	op, err := s.g.Submit(r.Context(), guard.Request{Route: r.PathValue("route"), Tenant: r.Header.Get("X-Tenant-Id"),
		Aggregate: r.Header.Get("X-Aggregate-Id"), Key: r.Header.Get("Idempotency-Key"), Epoch: epoch, Body: body})
	switch {
	case errors.Is(err, guard.ErrInvalid):
		fail(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, ledger.ErrFenced):
		fail(w, http.StatusPreconditionFailed, err.Error())
	case errors.Is(err, ledger.ErrConflict):
		fail(w, http.StatusUnprocessableEntity, err.Error())
	case err != nil:
		log.Printf("submit: %v", err)
		fail(w, http.StatusServiceUnavailable, "the ledger could not record the request; retry with the same key")
	default:
		code := map[string]int{ledger.Completed: 200, ledger.Failed: 502, ledger.Quarantined: 409,
			ledger.Superseded: 412, ledger.Dropped: 410}[op.State]
		if code == 0 {
			code = http.StatusAccepted // PENDING, IN_FLIGHT, UNCERTAIN
		}
		reply(w, code, map[string]any{"state": op.State, "downstream_status": op.Status, "note": op.Note})
	}
}

func reply(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, msg string) { reply(w, code, map[string]any{"error": msg}) }
