// Package guardclient calls a running guardd. It has no dependencies.
package guardclient

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Request is one mutation.
type Request struct {
	Route, Tenant, Aggregate, Key string
	Epoch                         int64
	Body                          []byte
}

// Result is what the guard knows about the operation.
type Result struct {
	HTTPStatus       int    `json:"-"`
	State            string `json:"state"`
	DownstreamStatus int    `json:"downstream_status"`
	Note             string `json:"note"`
}

// Errors the caller usually wants to tell apart.
var (
	ErrFenced   = errors.New("guard: the fencing epoch is stale")
	ErrConflict = errors.New("guard: the key was used with a different request")
)

// Client talks to one guardd.
type Client struct {
	BaseURL string
	Token   string
	HTTP    *http.Client
	// Retries is how many times a request is repeated when the daemon cannot be
	// reached or cannot record it. Repeating is safe: the key deduplicates.
	Retries int
}

// Submit sends a mutation through the guard. A nil error does not mean the
// downstream applied it: read Result.State.
func (c *Client) Submit(ctx context.Context, r Request) (Result, error) {
	var last error
	for attempt := 0; attempt <= c.Retries; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return Result{}, ctx.Err()
			case <-time.After(time.Duration(attempt) * 200 * time.Millisecond):
			}
		}
		res, retry, err := c.once(ctx, r)
		if !retry {
			return res, err
		}
		last = err
	}
	return Result{}, last
}

func (c *Client) once(ctx context.Context, r Request) (Result, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		strings.TrimRight(c.BaseURL, "/")+"/v1/ops/"+url.PathEscape(r.Route), bytes.NewReader(r.Body))
	if err != nil {
		return Result{}, false, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Tenant-Id", r.Tenant)
	req.Header.Set("X-Aggregate-Id", r.Aggregate)
	req.Header.Set("Idempotency-Key", r.Key)
	req.Header.Set("X-Fencing-Epoch", strconv.FormatInt(r.Epoch, 10))
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	h := c.HTTP
	if h == nil {
		h = &http.Client{Timeout: 30 * time.Second}
	}
	res, err := h.Do(req)
	if err != nil {
		return Result{}, true, err
	}
	defer func() { _ = res.Body.Close() }()
	var body struct {
		Result
		Error string `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<16)).Decode(&body); err != nil {
		return Result{}, false, fmt.Errorf("guard: HTTP %d with an unreadable body: %w", res.StatusCode, err)
	}
	body.HTTPStatus = res.StatusCode
	switch {
	case res.StatusCode == http.StatusPreconditionFailed:
		return body.Result, false, ErrFenced
	case res.StatusCode == http.StatusUnprocessableEntity:
		return body.Result, false, ErrConflict
	case res.StatusCode == http.StatusServiceUnavailable:
		return body.Result, true, fmt.Errorf("guard: %s", body.Error)
	case body.Error != "":
		return body.Result, false, fmt.Errorf("guard: HTTP %d: %s", res.StatusCode, body.Error)
	}
	return body.Result, false, nil
}

// Sign builds the X-Guard-Signature header of a webhook delivery.
func Sign(secret string, at time.Time, r Request) string {
	ts := strconv.FormatInt(at.Unix(), 10)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(strings.Join([]string{ts, r.Route, r.Tenant, r.Aggregate, r.Key, strconv.FormatInt(r.Epoch, 10)}, "\n") + "\n"))
	mac.Write(r.Body)
	return "t=" + ts + ",v1=" + hex.EncodeToString(mac.Sum(nil))
}
