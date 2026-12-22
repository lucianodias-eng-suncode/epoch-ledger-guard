// Package ledger is the durable state of the guard: an append-only, hash-chained
// audit log and the operations outbox, both in one SQLite database in WAL mode.
package ledger

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	_ "github.com/mattn/go-sqlite3" // SQLite driver

	"github.com/lucianodias-eng-suncode/epoch-ledger-guard/internal/canon"
)

// Operation states. COMPLETED, FAILED, SUPERSEDED and DROPPED are final.
const (
	Pending     = "PENDING"     // accepted, never sent
	InFlight    = "IN_FLIGHT"   // committed before the network call
	Uncertain   = "UNCERTAIN"   // sent, outcome unknown
	Completed   = "COMPLETED"   // the downstream applied it
	Failed      = "FAILED"      // the downstream refused it for good
	Quarantined = "QUARANTINED" // contract drift, waiting for a person
	Superseded  = "SUPERSEDED"  // a newer fencing epoch took over
	Dropped     = "DROPPED"     // a person discarded it from quarantine
)

// Genesis is the previous hash of the first event.
var Genesis = strings.Repeat("0", 64)

// Errors returned by Admit.
var (
	ErrFenced   = errors.New("fencing epoch is older than the newest one seen for this aggregate")
	ErrConflict = errors.New("idempotency key was already used with a different request")
	ErrNotFound = errors.New("operation not found")
)

const schema = `
CREATE TABLE IF NOT EXISTS events(
  seq INTEGER PRIMARY KEY AUTOINCREMENT, ts TEXT NOT NULL, type TEXT NOT NULL,
  tenant TEXT NOT NULL, aggregate TEXT NOT NULL, idem_key TEXT NOT NULL,
  epoch INTEGER NOT NULL, payload_hash TEXT NOT NULL, detail TEXT NOT NULL,
  prev_hash TEXT NOT NULL, hash TEXT NOT NULL UNIQUE);
CREATE TRIGGER IF NOT EXISTS events_no_update BEFORE UPDATE ON events
  BEGIN SELECT RAISE(ABORT,'ledger is append-only'); END;
CREATE TRIGGER IF NOT EXISTS events_no_delete BEFORE DELETE ON events
  BEGIN SELECT RAISE(ABORT,'ledger is append-only'); END;
CREATE TABLE IF NOT EXISTS ops(
  tenant TEXT NOT NULL, idem_key TEXT NOT NULL, route TEXT NOT NULL,
  aggregate TEXT NOT NULL, epoch INTEGER NOT NULL, payload_hash TEXT NOT NULL,
  body BLOB, shape TEXT NOT NULL, state TEXT NOT NULL, attempts INTEGER NOT NULL DEFAULT 0,
  status INTEGER NOT NULL DEFAULT 0, note TEXT NOT NULL DEFAULT '', next_at INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL,
  PRIMARY KEY(tenant, idem_key));
CREATE INDEX IF NOT EXISTS ops_due ON ops(state, next_at);
CREATE TABLE IF NOT EXISTS fences(
  tenant TEXT NOT NULL, aggregate TEXT NOT NULL, epoch INTEGER NOT NULL,
  PRIMARY KEY(tenant, aggregate));
CREATE TABLE IF NOT EXISTS contracts(route TEXT PRIMARY KEY, shape TEXT NOT NULL);
`

// Ledger is safe for concurrent use.
type Ledger struct {
	db  *sql.DB
	Now func() time.Time
}

// Op is one business operation. Body is erased once the state is final.
type Op struct {
	Tenant, Key, Route, Aggregate string
	Epoch                         int64
	PayloadHash                   string
	Body                          []byte
	Shape                         map[string]string
	State                         string
	Attempts, Status              int
	Note                          string
	CreatedAt                     int64
}

// Event is one line of the audit log.
type Event struct {
	Seq         int64  `json:"seq"`
	TS          string `json:"ts"`
	Type        string `json:"type"`
	Tenant      string `json:"tenant"`
	Aggregate   string `json:"aggregate"`
	Key         string `json:"key"`
	Epoch       int64  `json:"epoch"`
	PayloadHash string `json:"payload_hash"`
	Detail      string `json:"detail"`
	PrevHash    string `json:"prev_hash"`
	Hash        string `json:"hash"`
}

// Digest is the chain rule: the SHA-256 of the previous hash and every field of
// the event, one per line. No field may contain a newline.
func (e Event) Digest() string {
	return canon.Sum([]byte(strings.Join([]string{
		e.PrevHash, strconv.FormatInt(e.Seq, 10), e.TS, e.Type, e.Tenant, e.Aggregate,
		e.Key, strconv.FormatInt(e.Epoch, 10), e.PayloadHash, e.Detail,
	}, "\n")))
}

// Open creates or opens the database. Every commit is fsynced (synchronous=FULL),
// so an acknowledged event survives kill -9 and power loss on honest hardware.
func Open(path string) (*Ledger, error) {
	q := url.Values{}
	q.Set("_journal_mode", "WAL")
	q.Set("_synchronous", "FULL")
	q.Set("_busy_timeout", "10000")
	q.Set("_txlock", "immediate")
	db, err := sql.Open("sqlite3", "file:"+(&url.URL{Path: filepath.ToSlash(path)}).EscapedPath()+"?"+q.Encode())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // one writer: the order of events is the order of commits
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("open ledger: %w", err)
	}
	return &Ledger{db: db, Now: time.Now}, nil
}

// Lock makes sure only one daemon serves a ledger. A second one would treat the
// first one's live attempts as crash leftovers. It holds an exclusive SQLite
// transaction on a side file, which the operating system releases if we die.
func Lock(path string) (unlock func(), err error) {
	db, err := sql.Open("sqlite3", "file:"+(&url.URL{Path: filepath.ToSlash(path + ".lock")}).EscapedPath()+"?_busy_timeout=0&_txlock=exclusive")
	if err != nil {
		return nil, err
	}
	tx, err := db.Begin()
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("another guardd is already using %s: %w", path, err)
	}
	return func() { _ = tx.Rollback(); _ = db.Close() }, nil
}

// Close closes the database.
func (l *Ledger) Close() error { return l.db.Close() }

func (l *Ledger) tx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func (l *Ledger) append(tx *sql.Tx, typ string, o Op, detail map[string]any) error {
	e := Event{TS: l.Now().UTC().Format(time.RFC3339Nano), Type: typ, Tenant: o.Tenant,
		Aggregate: o.Aggregate, Key: o.Key, Epoch: o.Epoch, PayloadHash: o.PayloadHash, PrevHash: Genesis}
	err := tx.QueryRow(`SELECT seq, hash FROM events ORDER BY seq DESC LIMIT 1`).Scan(&e.Seq, &e.PrevHash)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	e.Seq++
	if detail == nil {
		detail = map[string]any{}
	}
	d, err := json.Marshal(detail) // compact, keys sorted, newlines escaped
	if err != nil {
		return err
	}
	e.Detail, e.Hash = string(d), ""
	e.Hash = e.Digest()
	_, err = tx.Exec(`INSERT INTO events VALUES(?,?,?,?,?,?,?,?,?,?,?)`, e.Seq, e.TS, e.Type,
		e.Tenant, e.Aggregate, e.Key, e.Epoch, e.PayloadHash, e.Detail, e.PrevHash, e.Hash)
	return err
}

const opCols = `tenant,idem_key,route,aggregate,epoch,payload_hash,body,shape,state,attempts,status,note,created_at`

type scanner interface{ Scan(...any) error }

func scanOp(s scanner) (Op, error) {
	var o Op
	var shape string
	err := s.Scan(&o.Tenant, &o.Key, &o.Route, &o.Aggregate, &o.Epoch, &o.PayloadHash, &o.Body,
		&shape, &o.State, &o.Attempts, &o.Status, &o.Note, &o.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return o, ErrNotFound
	}
	if err != nil {
		return o, err
	}
	return o, json.Unmarshal([]byte(shape), &o.Shape)
}

func get(tx *sql.Tx, tenant, key string) (Op, error) {
	return scanOp(tx.QueryRow(`SELECT `+opCols+` FROM ops WHERE tenant=? AND idem_key=?`, tenant, key))
}

// Get returns one operation.
func (l *Ledger) Get(ctx context.Context, tenant, key string) (Op, error) {
	return scanOp(l.db.QueryRowContext(ctx, `SELECT `+opCols+` FROM ops WHERE tenant=? AND idem_key=?`, tenant, key))
}

// Admit records a request in one transaction: duplicate check, fencing check and
// contract check. It returns the operation and whether this call created it.
// The first request seen for a route defines that route's contract.
func (l *Ledger) Admit(ctx context.Context, o Op) (Op, bool, error) {
	var out Op
	var created bool
	var refused error
	err := l.tx(ctx, func(tx *sql.Tx) error {
		old, err := get(tx, o.Tenant, o.Key)
		switch {
		case err == nil:
			if old.PayloadHash != o.PayloadHash || old.Route != o.Route || old.Aggregate != o.Aggregate {
				refused = ErrConflict
				return l.append(tx, "REJECTED_CONFLICT", o, map[string]any{"route": o.Route})
			}
			out = old
			return nil
		case !errors.Is(err, ErrNotFound):
			return err
		}
		var max int64
		err = tx.QueryRow(`SELECT epoch FROM fences WHERE tenant=? AND aggregate=?`, o.Tenant, o.Aggregate).Scan(&max)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil && o.Epoch < max {
			refused = ErrFenced
			return l.append(tx, "REJECTED_STALE_EPOCH", o, map[string]any{"newest_epoch": max, "route": o.Route})
		}
		if _, err := tx.Exec(`INSERT INTO fences VALUES(?,?,?) ON CONFLICT(tenant,aggregate) DO UPDATE SET epoch=excluded.epoch`,
			o.Tenant, o.Aggregate, o.Epoch); err != nil {
			return err
		}
		shape, err := json.Marshal(o.Shape)
		if err != nil {
			return err
		}
		o.State, o.CreatedAt = Pending, l.Now().Unix()
		var approved string
		var drift []string
		switch err := tx.QueryRow(`SELECT shape FROM contracts WHERE route=?`, o.Route).Scan(&approved); {
		case errors.Is(err, sql.ErrNoRows):
			if _, err := tx.Exec(`INSERT INTO contracts VALUES(?,?)`, o.Route, string(shape)); err != nil {
				return err
			}
		case err != nil:
			return err
		default:
			var want map[string]string
			if err := json.Unmarshal([]byte(approved), &want); err != nil {
				return err
			}
			drift = canon.Breaking(want, o.Shape)
		}
		detail := map[string]any{"route": o.Route}
		typ := "ACCEPTED"
		if len(drift) > 0 {
			drift = bounded(drift)
			o.State, typ, detail["drift"] = Quarantined, "QUARANTINED", drift
			o.Note = strings.Join(drift, "; ")
		}
		if _, err := tx.Exec(`INSERT INTO ops(`+opCols+`) VALUES(?,?,?,?,?,?,?,?,?,0,0,?,?)`, o.Tenant, o.Key, o.Route,
			o.Aggregate, o.Epoch, o.PayloadHash, o.Body, string(shape), o.State, o.Note, o.CreatedAt); err != nil {
			return err
		}
		out, created = o, true
		return l.append(tx, typ, o, detail)
	})
	if err == nil {
		err = refused
	}
	return out, created, err
}

// bounded keeps a drift report small: a hostile body can break thousands of
// long paths, and one oversized event would make the exported log unreadable.
func bounded(diff []string) []string {
	const items, size = 20, 200
	more := len(diff) - items
	if more > 0 {
		diff = diff[:items]
	}
	out := make([]string, 0, len(diff)+1)
	for _, d := range diff {
		if len(d) > size {
			d = strings.ToValidUTF8(d[:size], "") + "..."
		}
		out = append(out, d)
	}
	if more > 0 {
		out = append(out, fmt.Sprintf("and %d more", more))
	}
	return out
}

// Decide records what a person decided about an operation, only if it is still
// in state from. The check and the write share one transaction, so a decision
// can never land on an operation the daemon has just picked up.
func (l *Ledger) Decide(ctx context.Context, tenant, key, from, to string) error {
	return l.tx(ctx, func(tx *sql.Tx) error {
		o, err := get(tx, tenant, key)
		if err != nil {
			return err
		}
		if o.State != from {
			return fmt.Errorf("operation is %s, not %s", o.State, from)
		}
		const note = "set by operator"
		if _, err := tx.Exec(`UPDATE ops SET state=?, note=?, body=NULL WHERE tenant=? AND idem_key=?`, to, note, tenant, key); err != nil {
			return err
		}
		return l.append(tx, to, o, map[string]any{"status": o.Status, "note": note})
	})
}

// Claim moves an operation from one of the given states to IN_FLIGHT. It is the
// outbox commit: it happens before any byte leaves for the downstream. A newer
// fencing epoch supersedes the operation instead. ok is false if someone else
// holds it or the state changed.
func (l *Ledger) Claim(ctx context.Context, tenant, key string, from ...string) (op Op, ok bool, err error) {
	err = l.tx(ctx, func(tx *sql.Tx) error {
		o, err := get(tx, tenant, key)
		if err != nil {
			return err
		}
		op = o
		found := false
		for _, s := range from {
			found = found || s == o.State
		}
		if !found {
			return nil
		}
		var max int64
		if err := tx.QueryRow(`SELECT epoch FROM fences WHERE tenant=? AND aggregate=?`, tenant, o.Aggregate).Scan(&max); err != nil {
			return err
		}
		if o.Epoch < max {
			op.State = Superseded
			if _, err := tx.Exec(`UPDATE ops SET state=?, body=NULL WHERE tenant=? AND idem_key=?`, Superseded, tenant, key); err != nil {
				return err
			}
			return l.append(tx, Superseded, o, map[string]any{"newest_epoch": max})
		}
		op.State, ok = InFlight, true
		op.Attempts++
		if _, err := tx.Exec(`UPDATE ops SET state=?, attempts=? WHERE tenant=? AND idem_key=?`, InFlight, op.Attempts, tenant, key); err != nil {
			return err
		}
		return l.append(tx, "DISPATCH", o, map[string]any{"attempt": op.Attempts})
	})
	return op, ok, err
}

// Settle records the result of an attempt or of a probe.
func (l *Ledger) Settle(ctx context.Context, tenant, key, state string, status int, note string, next time.Time) (op Op, err error) {
	err = l.tx(ctx, func(tx *sql.Tx) error {
		o, err := get(tx, tenant, key)
		if err != nil {
			return err
		}
		if o.State != InFlight && o.State != Uncertain && o.State != Quarantined {
			op = o // already final: never overwrite a decision
			return nil
		}
		body := o.Body
		if state == Completed || state == Failed || state == Dropped {
			body = nil // the payload is not kept after the outcome is known
		}
		if _, err := tx.Exec(`UPDATE ops SET state=?, status=?, note=?, next_at=?, body=? WHERE tenant=? AND idem_key=?`,
			state, status, note, next.UnixMilli(), body, tenant, key); err != nil {
			return err
		}
		op = o
		op.State, op.Status, op.Note, op.Body = state, status, note, body
		return l.append(tx, state, o, map[string]any{"status": status, "note": note})
	})
	return op, err
}

// Defer postpones the next look at an operation without adding an event.
func (l *Ledger) Defer(ctx context.Context, tenant, key string, next time.Time) error {
	_, err := l.db.ExecContext(ctx, `UPDATE ops SET next_at=? WHERE tenant=? AND idem_key=?`, next.UnixMilli(), tenant, key)
	return err
}

// Approve releases a quarantined operation and accepts its shape as the new
// contract of the route.
func (l *Ledger) Approve(ctx context.Context, tenant, key string) error {
	return l.tx(ctx, func(tx *sql.Tx) error {
		o, err := get(tx, tenant, key)
		if err != nil {
			return err
		}
		if o.State != Quarantined {
			return fmt.Errorf("operation is %s, not %s", o.State, Quarantined)
		}
		shape, err := json.Marshal(o.Shape)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE contracts SET shape=? WHERE route=?`, string(shape), o.Route); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE ops SET state=?, next_at=0 WHERE tenant=? AND idem_key=?`, Pending, tenant, key); err != nil {
			return err
		}
		return l.append(tx, "APPROVED", o, map[string]any{"route": o.Route})
	})
}

// Recover turns every IN_FLIGHT left by a dead process into UNCERTAIN. It must
// run once at start-up, before traffic, while holding Lock. They are first looked
// at after grace, so a request still travelling has time to land.
func (l *Ledger) Recover(ctx context.Context, grace time.Duration) (n int, err error) {
	err = l.tx(ctx, func(tx *sql.Tx) error {
		ops, err := list(ctx, tx, `SELECT `+opCols+` FROM ops WHERE state=?`, InFlight)
		if err != nil {
			return err
		}
		for _, o := range ops {
			if _, err := tx.Exec(`UPDATE ops SET state=?, next_at=? WHERE tenant=? AND idem_key=?`, Uncertain, l.Now().Add(grace).UnixMilli(), o.Tenant, o.Key); err != nil {
				return err
			}
			if err := l.append(tx, "RECOVERED_UNCERTAIN", o, nil); err != nil {
				return err
			}
		}
		n = len(ops)
		return nil
	})
	return n, err
}

type querier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func list(ctx context.Context, q querier, query string, args ...any) ([]Op, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Op
	for rows.Next() {
		o, err := scanOp(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// ByState lists operations in a state, oldest first.
func (l *Ledger) ByState(ctx context.Context, state string) ([]Op, error) {
	return list(ctx, l.db, `SELECT `+opCols+` FROM ops WHERE state=? ORDER BY created_at, idem_key`, state)
}

// Due lists UNCERTAIN operations to look at and PENDING ones left behind.
func (l *Ledger) Due(ctx context.Context) ([]Op, error) {
	return list(ctx, l.db, `SELECT `+opCols+` FROM ops WHERE state IN(?,?) AND next_at<=? ORDER BY next_at, created_at LIMIT 100`,
		Uncertain, Pending, l.Now().UnixMilli())
}

// Head returns the last sequence number and hash. Keep it somewhere else to
// detect a ledger that was rewritten from the beginning or cut at the end.
func (l *Ledger) Head(ctx context.Context) (seq int64, hash string, err error) {
	err = l.db.QueryRowContext(ctx, `SELECT seq, hash FROM events ORDER BY seq DESC LIMIT 1`).Scan(&seq, &hash)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, Genesis, nil
	}
	return seq, hash, err
}

// Export writes the audit log as one JSON object per line.
func (l *Ledger) Export(ctx context.Context, w io.Writer) error {
	rows, err := l.db.QueryContext(ctx, `SELECT seq,ts,type,tenant,aggregate,idem_key,epoch,payload_hash,detail,prev_hash,hash FROM events ORDER BY seq`)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	for rows.Next() {
		var e Event
		if err := rows.Scan(&e.Seq, &e.TS, &e.Type, &e.Tenant, &e.Aggregate, &e.Key, &e.Epoch, &e.PayloadHash, &e.Detail, &e.PrevHash, &e.Hash); err != nil {
			return err
		}
		if err := enc.Encode(e); err != nil {
			return err
		}
	}
	return rows.Err()
}

// eventFields are the only keys a log line may have, spelled exactly like this.
var eventFields = []string{"seq", "ts", "type", "tenant", "aggregate", "key", "epoch", "payload_hash", "detail", "prev_hash", "hash"}

// decodeEvent is strict so that no two readers can see different events in the
// same line: no duplicate, missing, extra or differently cased keys, and no
// newline inside a field (it would move the boundaries of the hashed text).
func decodeEvent(line []byte) (e Event, err error) {
	if _, err = canon.Parse(line); err != nil {
		return e, err
	}
	var raw map[string]json.RawMessage
	if err = json.Unmarshal(line, &raw); err != nil {
		return e, err
	}
	for _, k := range eventFields {
		if _, ok := raw[k]; !ok {
			return e, fmt.Errorf("field %q is missing", k)
		}
	}
	if len(raw) != len(eventFields) {
		return e, errors.New("unexpected field")
	}
	if err = json.Unmarshal(line, &e); err != nil {
		return e, err
	}
	for _, v := range []string{e.TS, e.Type, e.Tenant, e.Aggregate, e.Key, e.PayloadHash, e.Detail, e.PrevHash, e.Hash} {
		if strings.ContainsRune(v, '\n') {
			return e, errors.New("newline inside a field")
		}
	}
	return e, nil
}

// Verify checks an exported log and returns the number of events and the head.
func Verify(r io.Reader) (int64, string, error) {
	lines := bufio.NewScanner(r)
	lines.Buffer(make([]byte, 64<<10), 4<<20)
	var n int64
	prev := Genesis
	for lines.Scan() {
		e, err := decodeEvent(lines.Bytes())
		switch {
		case err != nil:
			return n, prev, fmt.Errorf("line %d: %w", n+1, err)
		case e.Seq != n+1:
			return n, prev, fmt.Errorf("line %d: sequence %d, want %d", n+1, e.Seq, n+1)
		case e.PrevHash != prev:
			return n, prev, fmt.Errorf("event %d: previous hash does not match", e.Seq)
		case e.Hash != e.Digest():
			return n, prev, fmt.Errorf("event %d: content was changed", e.Seq)
		}
		n, prev = e.Seq, e.Hash
	}
	return n, prev, lines.Err()
}
