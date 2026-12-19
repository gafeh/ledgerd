// Command seed writes a small set of believable books so the console
// has something to show. It refuses to run twice.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/gafeh/ledgerd/internal/ledger"
	"github.com/gafeh/ledgerd/internal/money"
	"github.com/gafeh/ledgerd/internal/store"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "seed:", err)
		os.Exit(1)
	}
}

func run() error {
	dsn := os.Getenv("LEDGER_APP_DSN")
	if dsn == "" {
		return errors.New("set LEDGER_APP_DSN")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	st, err := store.Open(ctx, dsn)
	if err != nil {
		return err
	}
	defer st.Close()

	existing, err := st.ListAccounts(ctx)
	if err != nil {
		return err
	}
	for _, b := range existing {
		if b.Account.Name == "equity:opening-balance" {
			return errors.New("these books are already seeded, recreate the database to start over")
		}
	}

	// allow_negative really means "may carry a credit balance", which is
	// the normal state for liability, equity and revenue accounts.
	plan := []struct {
		name     string
		kind     ledger.AccountType
		currency string
	}{
		{"equity:opening-balance", ledger.Equity, "USD"},
		{"equity:opening-balance-jpy", ledger.Equity, "JPY"},
		{"revenue:transfer-fees", ledger.Revenue, "USD"},
		{"revenue:transfer-fees-jpy", ledger.Revenue, "JPY"},
		{"expense:bank-charges", ledger.Expense, "USD"},
		{"asset:wallet:avery", ledger.Asset, "USD"},
		{"asset:wallet:blake", ledger.Asset, "USD"},
		{"asset:wallet:nora", ledger.Asset, "USD"},
		{"asset:wallet:quinn", ledger.Asset, "USD"},
		{"asset:treasury:tokyo", ledger.Asset, "JPY"},
	}

	id := map[string]string{}
	for _, p := range plan {
		account, err := st.CreateAccount(ctx, p.name, p.kind, p.currency, !p.kind.Normal())
		if err != nil {
			return fmt.Errorf("create %s: %w", p.name, err)
		}
		id[p.name] = account.ID
		fmt.Printf("account   %-28s %s\n", p.name, p.currency)
	}

	fundings := []struct {
		to, amount, currency, reference, narration string
	}{
		{"asset:wallet:avery", "4200.00", "USD", "open-avery", "opening balance"},
		{"asset:wallet:blake", "1850.00", "USD", "open-blake", "opening balance"},
		{"asset:wallet:nora", "640.50", "USD", "open-nora", "opening balance"},
		{"asset:wallet:quinn", "95.25", "USD", "open-quinn", "opening balance"},
	}
	for _, f := range fundings {
		amount, err := money.Parse(f.currency, f.amount)
		if err != nil {
			return err
		}
		tx, err := ledger.Transfer(id["equity:opening-balance"], id[f.to], amount, f.reference, f.narration)
		if err != nil {
			return err
		}
		if _, _, err := st.CreateTransaction(ctx, "", tx); err != nil {
			return fmt.Errorf("fund %s: %w", f.to, err)
		}
		fmt.Printf("funding   %-28s %s %s\n", f.to, f.amount, f.currency)
	}

	// JPY has no decimal places, so a whole-yen amount is exact.
	yen, err := money.Parse("JPY", "1750000")
	if err != nil {
		return err
	}
	yenTx, err := ledger.Transfer(id["equity:opening-balance-jpy"], id["asset:treasury:tokyo"], yen, "open-tokyo", "opening balance")
	if err != nil {
		return err
	}
	if _, _, err := st.CreateTransaction(ctx, "", yenTx); err != nil {
		return err
	}
	fmt.Printf("funding   %-28s 1750000 JPY\n", "asset:treasury:tokyo")

	// Payments with a fee are three-leg transactions: the sender is
	// credited, the recipient and the fee revenue account take the rest.
	payments := []struct {
		from, to, gross, fee, reference, narration string
	}{
		{"asset:wallet:avery", "asset:wallet:blake", "250.00", "1.25", "pay-1001", "rent share"},
		{"asset:wallet:blake", "asset:wallet:nora", "80.00", "0.40", "pay-1002", "groceries"},
		{"asset:wallet:avery", "asset:wallet:quinn", "500.00", "2.50", "pay-1003", "invoice 118"},
		{"asset:wallet:nora", "asset:wallet:avery", "120.75", "0.60", "pay-1004", "refund"},
	}
	for _, p := range payments {
		gross, err := money.Parse("USD", p.gross)
		if err != nil {
			return err
		}
		fee, err := money.Parse("USD", p.fee)
		if err != nil {
			return err
		}
		total, err := gross.Add(fee)
		if err != nil {
			return err
		}
		debit, err := total.Neg()
		if err != nil {
			return err
		}
		feeCredit, err := fee.Neg()
		if err != nil {
			return err
		}

		tx := ledger.Transaction{
			Reference: p.reference,
			Narration: p.narration,
			Postings: []ledger.Posting{
				{AccountID: id[p.from], Amount: debit},
				{AccountID: id[p.to], Amount: gross},
				{AccountID: id["revenue:transfer-fees"], Amount: feeCredit},
			},
		}
		if _, _, err := st.CreateTransaction(ctx, "", tx); err != nil {
			return fmt.Errorf("payment %s: %w", p.reference, err)
		}
		fmt.Printf("payment   %-28s %s USD with %s fee\n", p.reference, p.gross, p.fee)
	}

	charge, err := money.Parse("USD", "14.00")
	if err != nil {
		return err
	}
	chargeTx, err := ledger.Transfer(id["asset:wallet:quinn"], id["expense:bank-charges"], charge, "chg-9001", "monthly account fee")
	if err != nil {
		return err
	}
	if _, _, err := st.CreateTransaction(ctx, "", chargeTx); err != nil {
		return err
	}
	fmt.Println("charge    chg-9001                     14.00 USD")

	// Leave evidence of an idempotent retry in the books.
	retry, err := ledger.Transfer(id["asset:wallet:avery"], id["asset:wallet:nora"],
		money.MustParse("USD", "60.00"), "pay-1005", "retried once")
	if err != nil {
		return err
	}
	if _, _, err := st.CreateTransaction(ctx, "seed-retry-key", retry); err != nil {
		return err
	}
	if _, replayed, err := st.CreateTransaction(ctx, "seed-retry-key", retry); err != nil {
		return err
	} else if !replayed {
		return errors.New("the retry posted twice, which should be impossible")
	}
	fmt.Println("payment   pay-1005                     60.00 USD, sent twice, posted once")

	rec, err := st.Reconcile(ctx)
	if err != nil {
		return err
	}
	if !rec.Balanced {
		return errors.New("seeded books do not balance")
	}
	fmt.Printf("\n%d accounts, %d transactions, %d postings, the books balance\n",
		rec.AccountCount, rec.TransactionCount, rec.PostingCount)
	return nil
}
