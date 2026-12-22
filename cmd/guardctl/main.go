// Command guardctl inspects and repairs a guard ledger.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/lucianodias-eng-suncode/epoch-ledger-guard/internal/ledger"
)

const usage = `usage: guardctl [-db guard.db] <command>
  verify FILE [-head HASH]   check an exported log (no database needed)
  export                     write the audit log as NDJSON to stdout
  head                       print the last sequence number and hash
  list STATE                 QUARANTINED, UNCERTAIN, FAILED, ...
  approve TENANT KEY         accept the new contract and send the operation
  drop TENANT KEY            discard a quarantined operation
  resolve TENANT KEY applied|refused
                             record what a person confirmed about an UNCERTAIN one`

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "guardctl:", err)
		os.Exit(1)
	}
}

func run(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("guardctl", flag.ContinueOnError)
	db := fs.String("db", "guard.db", "ledger database")
	if err := fs.Parse(args); err != nil {
		return err
	}
	a := fs.Args()
	if len(a) == 0 {
		return errors.New(usage)
	}
	ctx := context.Background()
	if a[0] == "verify" {
		if len(a) != 2 && (len(a) != 4 || a[2] != "-head") {
			return errors.New(usage)
		}
		f, err := os.Open(a[1])
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		n, head, err := ledger.Verify(f)
		if err != nil {
			return err
		}
		if len(a) == 4 && a[3] != head {
			return fmt.Errorf("chain is consistent but its head is %s, not the expected one", head)
		}
		_, err = fmt.Fprintf(out, "OK: %d events, head %s\n", n, head)
		return err
	}
	if _, err := os.Stat(*db); err != nil {
		return fmt.Errorf("no ledger at %s", *db)
	}
	l, err := ledger.Open(*db)
	if err != nil {
		return err
	}
	defer func() { _ = l.Close() }()
	switch {
	case a[0] == "export" && len(a) == 1:
		return l.Export(ctx, out)
	case a[0] == "head" && len(a) == 1:
		seq, hash, err := l.Head(ctx)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "%d %s\n", seq, hash)
		return err
	case a[0] == "list" && len(a) == 2:
		ops, err := l.ByState(ctx, a[1])
		if err != nil {
			return err
		}
		for _, o := range ops {
			fmt.Fprintf(out, "%s %s route=%s epoch=%d attempts=%d %s\n", o.Tenant, o.Key, o.Route, o.Epoch, o.Attempts, o.Note)
		}
		return nil
	case a[0] == "approve" && len(a) == 3:
		return l.Approve(ctx, a[1], a[2])
	case (a[0] == "drop" && len(a) == 3) || (a[0] == "resolve" && len(a) == 4):
		want, to := ledger.Quarantined, ledger.Dropped
		if a[0] == "resolve" {
			want = ledger.Uncertain
			to = map[string]string{"applied": ledger.Completed, "refused": ledger.Failed}[a[3]]
			if to == "" {
				return errors.New(usage)
			}
		}
		return l.Decide(ctx, a[1], a[2], want, to)
	}
	return errors.New(usage)
}
