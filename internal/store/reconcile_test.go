package store

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/gafeh/ledgerd/internal/ledger"
	"github.com/gafeh/ledgerd/internal/money"
)

// ownerConn opens a connection as the table owner, which is the only
// role that can corrupt a balance. Tests use it to prove that
// reconciliation detects corruption rather than always saying "fine".
func ownerConn(t *testing.T, ctx context.Context) *pgx.Conn {
	t.Helper()
	dsn := os.Getenv("LEDGER_TEST_OWNER_DSN")
	if dsn == "" {
		t.Skip("set LEDGER_TEST_OWNER_DSN to run corruption tests")
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("owner connect: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func TestReconcileReportsBalanced(t *testing.T) {
	s, ctx := open(t)
	from := fund(t, s, ctx, "USD")
	to := user(t, s, ctx, "USD")

	tx, err := ledger.Transfer(from.ID, to.ID, money.MustParse("USD", "33.33"), uniq("ref"), "reconcile")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.CreateTransaction(ctx, "", tx); err != nil {
		t.Fatal(err)
	}

	rec, err := s.Reconcile(ctx)
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if !rec.Balanced {
		t.Fatalf("not balanced: drift=%v unbalanced=%v", rec.BalanceDrift, rec.UnbalancedTransactions)
	}
	if rec.PostingCount < 2 || rec.AccountCount < 2 {
		t.Errorf("counts look wrong: %+v", rec)
	}
	for _, r := range rec.Residuals {
		if !r.Total.IsZero() {
			t.Errorf("residual %s %s, want zero", r.Total, r.Currency)
		}
	}
}

func TestReconcileDetectsBalanceDrift(t *testing.T) {
	s, ctx := open(t)
	owner := ownerConn(t, ctx)

	from := fund(t, s, ctx, "USD")
	to := user(t, s, ctx, "USD")
	tx, err := ledger.Transfer(from.ID, to.ID, money.MustParse("USD", "60.00"), uniq("ref"), "drift test")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.CreateTransaction(ctx, "", tx); err != nil {
		t.Fatal(err)
	}

	// Corrupt the cached balance by one minor unit, behind the ledger's back.
	if _, err := owner.Exec(ctx,
		`UPDATE accounts SET balance_minor = balance_minor + 1 WHERE id = $1`, to.ID); err != nil {
		t.Fatalf("corrupt: %v", err)
	}
	restored := false
	defer func() {
		if !restored {
			_, _ = owner.Exec(context.Background(),
				`UPDATE accounts SET balance_minor = balance_minor - 1 WHERE id = $1`, to.ID)
		}
	}()

	rec, err := s.Reconcile(ctx)
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if rec.Balanced {
		t.Fatal("reconciliation reported balanced on a corrupted balance")
	}

	var found *AccountDrift
	for i := range rec.BalanceDrift {
		if rec.BalanceDrift[i].AccountID == to.ID {
			found = &rec.BalanceDrift[i]
		}
	}
	if found == nil {
		t.Fatalf("corrupted account not in drift report: %+v", rec.BalanceDrift)
	}
	if found.Stored.String() != "60.01" || found.Computed.String() != "60.00" {
		t.Errorf("drift = stored %s computed %s, want 60.01 and 60.00", found.Stored, found.Computed)
	}
	if found.Difference.String() != "0.01" {
		t.Errorf("difference = %s, want 0.01", found.Difference)
	}

	if _, err := owner.Exec(ctx,
		`UPDATE accounts SET balance_minor = balance_minor - 1 WHERE id = $1`, to.ID); err != nil {
		t.Fatalf("restore: %v", err)
	}
	restored = true

	rec, err = s.Reconcile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !rec.Balanced {
		t.Fatalf("still unbalanced after restore: %+v", rec.BalanceDrift)
	}
}

// A reconciliation run must not be confused by writes landing while it
// reads. The snapshot isolation in Reconcile is what makes this pass.
func TestReconcileUnderConcurrentWrites(t *testing.T) {
	s, ctx := open(t)
	from := fund(t, s, ctx, "USD")
	to := user(t, s, ctx, "USD")

	done := make(chan struct{})
	go func() {
		defer close(done)
		deadline := time.Now().Add(1500 * time.Millisecond)
		for i := 0; time.Now().Before(deadline); i++ {
			tx, err := ledger.Transfer(from.ID, to.ID, money.MustParse("USD", "0.01"), uniq("churn"), "churn")
			if err != nil {
				return
			}
			if _, _, err := s.CreateTransaction(ctx, "", tx); err != nil {
				return
			}
		}
	}()

	for i := 0; i < 5; i++ {
		rec, err := s.Reconcile(ctx)
		if err != nil {
			t.Fatalf("reconcile during writes: %v", err)
		}
		if !rec.Balanced {
			t.Fatalf("false positive while writing: drift=%v unbalanced=%v",
				rec.BalanceDrift, rec.UnbalancedTransactions)
		}
	}
	<-done
}

func TestTrialBalanceNetsToZero(t *testing.T) {
	s, ctx := open(t)
	from := fund(t, s, ctx, "USD")
	to := user(t, s, ctx, "USD")

	tx, err := ledger.Transfer(from.ID, to.ID, money.MustParse("USD", "18.00"), uniq("ref"), "trial")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.CreateTransaction(ctx, "", tx); err != nil {
		t.Fatal(err)
	}

	tb, err := s.TrialBalance(ctx)
	if err != nil {
		t.Fatalf("trial balance: %v", err)
	}
	if !tb.Balanced {
		t.Fatalf("trial balance does not net to zero: %+v", tb.Totals)
	}
	if len(tb.Rows) == 0 {
		t.Fatal("no trial balance rows")
	}
	for _, total := range tb.Totals {
		if !total.Total.IsZero() {
			t.Errorf("%s total = %s, want zero", total.Currency, total.Total)
		}
	}
}
