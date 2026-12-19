// Command reconcile prints a reconciliation report and exits 1 if the
// ledger does not balance. Suitable for cron or a CI gate.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/gafeh/ledgerd/internal/store"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "reconcile:", err)
		os.Exit(2)
	}
}

func run() error {
	dsn := os.Getenv("LEDGER_APP_DSN")
	if dsn == "" {
		return errors.New("set LEDGER_APP_DSN")
	}
	asJSON := len(os.Args) > 1 && os.Args[1] == "--json"

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	st, err := store.Open(ctx, dsn)
	if err != nil {
		return err
	}
	defer st.Close()

	rec, err := st.Reconcile(ctx)
	if err != nil {
		return err
	}

	if asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rec); err != nil {
			return err
		}
	} else {
		fmt.Printf("checked   %s (%d ms)\n", rec.CheckedAt.Format(time.RFC3339), rec.TookMS)
		fmt.Printf("scope     %d accounts, %d transactions, %d postings\n",
			rec.AccountCount, rec.TransactionCount, rec.PostingCount)
		for _, r := range rec.Residuals {
			fmt.Printf("residual  %s %s\n", r.Total, r.Currency)
		}
		for _, d := range rec.BalanceDrift {
			fmt.Printf("DRIFT     %s stored %s, computed %s, difference %s\n",
				d.Name, d.Stored, d.Computed, d.Difference)
		}
		for _, t := range rec.UnbalancedTransactions {
			fmt.Printf("UNBALANCED %s residual %s %s across %d leg(s)\n",
				t.TransactionID, t.Residual, t.Currency, t.LegCount)
		}
		if rec.Balanced {
			fmt.Println("result    the books balance")
		} else {
			fmt.Println("result    THE BOOKS DO NOT BALANCE")
		}
	}

	if !rec.Balanced {
		os.Exit(1)
	}
	return nil
}
