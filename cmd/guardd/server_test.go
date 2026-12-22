package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lucianodias-eng-suncode/epoch-ledger-guard/internal/guard"
	"github.com/lucianodias-eng-suncode/epoch-ledger-guard/internal/ledger"
)

func newServer(t *testing.T, token, secret string) http.Handler {
	t.Helper()
	down := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(down.Close)
	l, err := ledger.Open(filepath.Join(t.TempDir(), "g.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	g := guard.New(l, map[string]guard.Route{"r": {URL: down.URL}}, time.Second)
	return (&server{g: g, token: token, secret: secret, skew: 5 * time.Minute}).handler()
}

func call(h http.Handler, path, host, body string, headers map[string]string) int {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r.Host = host
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w.Code
}

func headers(key, epoch string) map[string]string {
	return map[string]string{"X-Tenant-Id": "t", "X-Aggregate-Id": "a", "Idempotency-Key": key, "X-Fencing-Epoch": epoch}
}

const local = "127.0.0.1:8787"

func TestStatusMapping(t *testing.T) {
	h := newServer(t, "", "")
	for _, c := range []struct {
		body, key, epoch string
		want             int
	}{
		{`{"v":1}`, "k1", "5", 200},
		{`{"v":1}`, "k1", "5", 200},
		{`{"v":2}`, "k1", "5", 422},
		{`{"v":1}`, "k2", "4", 412},
		{`{"v":"1"}`, "k3", "5", 409},
		{`{`, "k4", "5", 400},
		{`{"v":1}`, "k5", "x", 400},
		{`{"v":1}`, "bad key", "5", 400},
		{`"` + strings.Repeat("a", maxBody) + `"`, "k6", "5", 413},
	} {
		if got := call(h, "/v1/ops/r", local, c.body, headers(c.key, c.epoch)); got != c.want {
			t.Errorf("%s %s: %d, want %d", c.key, c.epoch, got, c.want)
		}
	}
}

func TestDNSRebindingIsRefused(t *testing.T) {
	h := newServer(t, "", "")
	for host, want := range map[string]int{"evil.example": 421, "evil.example:8787": 421, "localhost": 200, "[::1]:8787": 200} {
		if got := call(h, "/v1/ops/r", host, `{}`, headers("k", "1")); got != want {
			t.Errorf("%s: %d", host, got)
		}
	}
}

func TestToken(t *testing.T) {
	h := newServer(t, "s3cret", "")
	with := headers("k", "1")
	if got := call(h, "/v1/ops/r", "guard.internal", `{}`, with); got != 401 {
		t.Fatal(got)
	}
	with["Authorization"] = "Bearer wrong"
	if got := call(h, "/v1/ops/r", "guard.internal", `{}`, with); got != 401 {
		t.Fatal(got)
	}
	with["Authorization"] = "Bearer s3cret"
	if got := call(h, "/v1/ops/r", "guard.internal", `{}`, with); got != 200 {
		t.Fatal(got)
	}
}

func sign(secret string, at time.Time, h map[string]string, body string) string {
	hd := http.Header{}
	for k, v := range h {
		hd.Set(k, v)
	}
	ts := strconv.FormatInt(at.Unix(), 10)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(SigningString(ts, "r", hd, []byte(body)))
	return "t=" + ts + ",v1=" + hex.EncodeToString(mac.Sum(nil))
}

func TestWebhookSignature(t *testing.T) {
	if got := call(newServer(t, "", ""), "/v1/webhooks/r", local, `{}`, headers("k", "1")); got != 404 {
		t.Fatal(got)
	}
	h := newServer(t, "", "shh")
	good := headers("k", "1")
	good["X-Guard-Signature"] = sign("shh", time.Now(), good, `{"v":1}`)
	if got := call(h, "/v1/webhooks/r", "public.example", `{"v":1}`, good); got != 200 {
		t.Fatal(got)
	}
	replayedAsAnotherKey := headers("other", "1")
	replayedAsAnotherKey["X-Guard-Signature"] = good["X-Guard-Signature"]
	old, wrong := headers("k", "1"), headers("k", "1")
	old["X-Guard-Signature"] = sign("shh", time.Now().Add(-time.Hour), old, `{"v":1}`)
	wrong["X-Guard-Signature"] = sign("nope", time.Now(), wrong, `{"v":1}`)
	for name, m := range map[string]map[string]string{"moved": replayedAsAnotherKey, "old": old, "wrong": wrong,
		"none": headers("k", "1"), "junk": {"X-Guard-Signature": "t=1,v1=zz"}} {
		if got := call(h, "/v1/webhooks/r", local, `{"v":1}`, m); got != 401 {
			t.Errorf("%s: %d", name, got)
		}
	}
	if got := call(h, "/v1/webhooks/r", local, `{"v":2}`, good); got != 401 {
		t.Error("changed body accepted", got)
	}
}

// The SDKs and the daemon must agree byte for byte.
func TestSharedSignatureVector(t *testing.T) {
	raw, err := os.ReadFile("../../testdata/webhook-vector.json")
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Secret, Route, Tenant, Aggregate, Key, Body, Signature string
		Timestamp, Epoch                                       int64
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	h := http.Header{}
	for k, val := range headers(v.Key, strconv.FormatInt(v.Epoch, 10)) {
		h.Set(k, val)
	}
	h.Set("X-Tenant-Id", v.Tenant)
	h.Set("X-Aggregate-Id", v.Aggregate)
	h.Set("X-Guard-Signature", v.Signature)
	if !Signed(v.Secret, h, v.Route, []byte(v.Body), time.Unix(v.Timestamp, 0), time.Minute) {
		t.Fatal("vector rejected")
	}
}

func TestOneLine(t *testing.T) {
	if got := oneLine("a\r\nfake entry"); strings.ContainsAny(got, "\r\n") {
		t.Fatalf("line breaks kept: %q", got)
	}
}
