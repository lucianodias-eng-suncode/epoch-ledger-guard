package guardclient

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"
)

func TestSignatureVector(t *testing.T) {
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
	got := Sign(v.Secret, time.Unix(v.Timestamp, 0), Request{v.Route, v.Tenant, v.Aggregate, v.Key, v.Epoch, []byte(v.Body)})
	if got != v.Signature {
		t.Fatal(got)
	}
}

func TestSubmit(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		body, _ := io.ReadAll(r.Body)
		switch {
		case r.Header.Get("Idempotency-Key") == "stale":
			w.WriteHeader(412)
			_, _ = io.WriteString(w, `{"error":"old"}`)
		case r.Header.Get("Idempotency-Key") == "busy" && calls == 1:
			w.WriteHeader(503)
			_, _ = io.WriteString(w, `{"error":"retry"}`)
		case r.URL.Path == "/v1/ops/pay" && r.Header.Get("Authorization") == "Bearer t" && string(body) == `{}`:
			_, _ = io.WriteString(w, `{"state":"COMPLETED","downstream_status":200,"note":""}`)
		default:
			w.WriteHeader(400)
			_, _ = io.WriteString(w, `{"error":"bad"}`)
		}
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL + "/", Token: "t", Retries: 2}
	res, err := c.Submit(context.Background(), Request{Route: "pay", Key: "busy", Body: []byte(`{}`)})
	if err != nil || res.State != "COMPLETED" || calls != 2 {
		t.Fatal(res, err, calls)
	}
	if _, err := c.Submit(context.Background(), Request{Route: "pay", Key: "stale", Body: []byte(`{}`)}); !errors.Is(err, ErrFenced) {
		t.Fatal(err)
	}
}
