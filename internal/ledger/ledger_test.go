package ledger_test

import (
	"errors"
	"testing"

	"github.com/gafeh/ledgerd/internal/ledger"
	"github.com/gafeh/ledgerd/internal/money"
)

func posting(acct, code, amt string) ledger.Posting {
	return ledger.Posting{AccountID: acct, Amount: money.MustParse(code, amt)}
}

func TestValidateAcceptsBalanced(t *testing.T) {
	cases := map[string][]ledger.Posting{
		"two legs": {
			posting("cash", "USD", "100.00"),
			posting("revenue", "USD", "-100.00"),
		},
		"split across three legs": {
			posting("cash", "USD", "100.00"),
			posting("fees", "USD", "-2.50"),
			posting("revenue", "USD", "-97.50"),
		},
		"two currencies each balanced": {
			posting("usd_cash", "USD", "100.00"),
			posting("usd_clearing", "USD", "-100.00"),
			posting("ngn_cash", "NGN", "150000.00"),
			posting("ngn_clearing", "NGN", "-150000.00"),
		},
		"zero-decimal currency": {
			posting("jpy_cash", "JPY", "5000"),
			posting("jpy_revenue", "JPY", "-5000"),
		},
	}
	for name, postings := range cases {
		tx := ledger.Transaction{Postings: postings}
		if err := tx.Validate(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestValidateRejectsUnbalanced(t *testing.T) {
	tx := ledger.Transaction{Postings: []ledger.Posting{
		posting("cash", "USD", "100.00"),
		posting("revenue", "USD", "-99.99"),
	}}
	err := tx.Validate()
	var unb *ledger.UnbalancedError
	if !errors.As(err, &unb) {
		t.Fatalf("err = %v, want UnbalancedError", err)
	}
	if unb.Residuals["USD"] != "0.01" {
		t.Fatalf("residual = %q, want 0.01", unb.Residuals["USD"])
	}
}

func TestValidateRejectsPerCurrencyImbalance(t *testing.T) {
	// Nets to zero if you ignore currency, which is exactly the bug.
	tx := ledger.Transaction{Postings: []ledger.Posting{
		posting("usd_cash", "USD", "100.00"),
		posting("ngn_cash", "NGN", "-100.00"),
	}}
	var unb *ledger.UnbalancedError
	if !errors.As(tx.Validate(), &unb) {
		t.Fatal("expected UnbalancedError for cross-currency netting")
	}
	if len(unb.Residuals) != 2 {
		t.Fatalf("residuals = %v, want both currencies", unb.Residuals)
	}
}

func TestValidateStructuralErrors(t *testing.T) {
	cases := []struct {
		name string
		tx   ledger.Transaction
		want error
	}{
		{"single posting", ledger.Transaction{Postings: []ledger.Posting{
			posting("cash", "USD", "100.00"),
		}}, ledger.ErrTooFewPostings},
		{"no postings", ledger.Transaction{}, ledger.ErrTooFewPostings},
		{"zero leg", ledger.Transaction{Postings: []ledger.Posting{
			posting("cash", "USD", "100.00"),
			posting("revenue", "USD", "-100.00"),
			posting("noop", "USD", "0.00"),
		}}, ledger.ErrZeroPosting},
		{"missing account", ledger.Transaction{Postings: []ledger.Posting{
			posting("", "USD", "100.00"),
			posting("revenue", "USD", "-100.00"),
		}}, ledger.ErrMissingAccount},
		{"no currency", ledger.Transaction{Postings: []ledger.Posting{
			{AccountID: "cash"},
			posting("revenue", "USD", "-100.00"),
		}}, ledger.ErrNoCurrency},
	}
	for _, c := range cases {
		if err := c.tx.Validate(); !errors.Is(err, c.want) {
			t.Errorf("%s: err = %v, want %v", c.name, err, c.want)
		}
	}
}

func TestTransfer(t *testing.T) {
	tx, err := ledger.Transfer("alice", "bob", money.MustParse("USD", "25.00"), "ref-1", "lunch")
	if err != nil {
		t.Fatal(err)
	}
	if len(tx.Postings) != 2 {
		t.Fatalf("postings = %d, want 2", len(tx.Postings))
	}
	if !tx.Postings[0].IsDebit() || tx.Postings[0].AccountID != "bob" {
		t.Errorf("first leg should debit bob, got %+v", tx.Postings[0])
	}
	if tx.Postings[1].Amount.String() != "-25.00" {
		t.Errorf("credit leg = %q, want -25.00", tx.Postings[1].Amount)
	}
	if err := tx.Validate(); err != nil {
		t.Errorf("Transfer produced invalid tx: %v", err)
	}
}

func TestTransferRejectsNonPositive(t *testing.T) {
	for _, amt := range []string{"0.00", "-5.00"} {
		if _, err := ledger.Transfer("a", "b", money.MustParse("USD", amt), "r", "n"); err == nil {
			t.Errorf("Transfer(%s) should fail", amt)
		}
	}
}

func TestCurrencies(t *testing.T) {
	tx := ledger.Transaction{Postings: []ledger.Posting{
		posting("a", "NGN", "1.00"),
		posting("b", "NGN", "-1.00"),
		posting("c", "USD", "1.00"),
		posting("d", "USD", "-1.00"),
	}}
	got := tx.Currencies()
	if len(got) != 2 || got[0] != "NGN" || got[1] != "USD" {
		t.Fatalf("Currencies = %v", got)
	}
}
