package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/gafeh/ledgerd/internal/ledger"
	"github.com/gafeh/ledgerd/internal/money"
)

func open(t *testing.T) (*Store, context.Context) {
	t.Helper()
	dsn := os.Getenv("LEDGER_TEST_DSN")
	if dsn == "" {
		t.Skip("set LEDGER_TEST_DSN to run store tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)

	s, err := Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(s.Close)
	return s, ctx
}

// uniq keeps runs independent without deleting history, which the
// schema forbids anyway.
func uniq(prefix string) string {
	return fmt.Sprintf("%s-%d", prefix, time.Now().UnixNano())
}

func fund(t *testing.T, s *Store, ctx context.Context, currency string) ledger.Account {
	t.Helper()
	a, err := s.CreateAccount(ctx, uniq("equity:funding"), ledger.Equity, currency, true)
	if err != nil {
		t.Fatalf("create funding account: %v", err)
	}
	return a
}

func user(t *testing.T, s *Store, ctx context.Context, currency string) ledger.Account {
	t.Helper()
	a, err := s.CreateAccount(ctx, uniq("asset:user"), ledger.Asset, currency, false)
	if err != nil {
		t.Fatalf("create user account: %v", err)
	}
	return a
}

func balance(t *testing.T, s *Store, ctx context.Context, id string) string {
	t.Helper()
	b, err := s.GetAccount(ctx, id)
	if err != nil {
		t.Fatalf("get account: %v", err)
	}
	return b.Amount.String()
}

func TestAccountStartsAtZero(t *testing.T) {
	s, ctx := open(t)
	a := user(t, s, ctx, "NGN")
	if got := balance(t, s, ctx, a.ID); got != "0.00" {
		t.Fatalf("opening balance = %s, want 0.00", got)
	}
}

func TestTransferMovesBalances(t *testing.T) {
	s, ctx := open(t)
	from := fund(t, s, ctx, "USD")
	to := user(t, s, ctx, "USD")

	tx, err := ledger.Transfer(from.ID, to.ID, money.MustParse("USD", "250.75"), uniq("ref"), "initial funding")
	if err != nil {
		t.Fatal(err)
	}
	saved, replayed, err := s.CreateTransaction(ctx, "", tx)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if replayed {
		t.Fatal("first write reported as a replay")
	}
	if len(saved.Postings) != 2 || saved.ID == "" {
		t.Fatalf("saved = %+v", saved)
	}

	if got := balance(t, s, ctx, to.ID); got != "250.75" {
		t.Errorf("destination = %s, want 250.75", got)
	}
	if got := balance(t, s, ctx, from.ID); got != "-250.75" {
		t.Errorf("source = %s, want -250.75", got)
	}
}

func TestInsufficientFunds(t *testing.T) {
	s, ctx := open(t)
	from := user(t, s, ctx, "USD") // allow_negative is false
	to := user(t, s, ctx, "USD")

	tx, err := ledger.Transfer(from.ID, to.ID, money.MustParse("USD", "1.00"), uniq("ref"), "overdraw")
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = s.CreateTransaction(ctx, "", tx)
	if !errors.Is(err, ErrInsufficientFunds) {
		t.Fatalf("err = %v, want ErrInsufficientFunds", err)
	}
	if got := balance(t, s, ctx, to.ID); got != "0.00" {
		t.Errorf("destination moved on a failed transfer: %s", got)
	}
}

func TestDuplicateReferenceIsRejected(t *testing.T) {
	s, ctx := open(t)
	from := fund(t, s, ctx, "USD")
	to := user(t, s, ctx, "USD")
	ref := uniq("ref")

	first, _ := ledger.Transfer(from.ID, to.ID, money.MustParse("USD", "3.00"), ref, "")
	if _, _, err := s.CreateTransaction(ctx, "", first); err != nil {
		t.Fatal(err)
	}
	second, _ := ledger.Transfer(from.ID, to.ID, money.MustParse("USD", "4.00"), ref, "")
	if _, _, err := s.CreateTransaction(ctx, "", second); !errors.Is(err, ErrDuplicateReference) {
		t.Fatalf("err = %v, want ErrDuplicateReference", err)
	}
	if got := balance(t, s, ctx, to.ID); got != "3.00" {
		t.Fatalf("balance = %s, want 3.00", got)
	}
}

func TestIdempotentReplay(t *testing.T) {
	s, ctx := open(t)
	from := fund(t, s, ctx, "USD")
	to := user(t, s, ctx, "USD")
	key := uniq("idem")

	// The same transaction, reference included, submitted twice. The
	// key must be claimed before the reference index is touched.
	tx, err := ledger.Transfer(from.ID, to.ID, money.MustParse("USD", "40.00"), uniq("ref"), "paycheck")
	if err != nil {
		t.Fatal(err)
	}

	first, replayed, err := s.CreateTransaction(ctx, key, tx)
	if err != nil || replayed {
		t.Fatalf("first: %v replayed=%v", err, replayed)
	}
	second, replayed, err := s.CreateTransaction(ctx, key, tx)
	if err != nil {
		t.Fatalf("second: %v", err)
	}
	if !replayed {
		t.Fatal("second write was not reported as a replay")
	}
	if second.ID != first.ID {
		t.Fatalf("replay returned %s, want %s", second.ID, first.ID)
	}
	if got := balance(t, s, ctx, to.ID); got != "40.00" {
		t.Fatalf("balance = %s, want 40.00, the replay posted twice", got)
	}
}

func TestIdempotencyKeyReuseWithDifferentBody(t *testing.T) {
	s, ctx := open(t)
	from := fund(t, s, ctx, "USD")
	to := user(t, s, ctx, "USD")
	key := uniq("idem")

	a, _ := ledger.Transfer(from.ID, to.ID, money.MustParse("USD", "10.00"), uniq("ref"), "")
	if _, _, err := s.CreateTransaction(ctx, key, a); err != nil {
		t.Fatal(err)
	}
	b, _ := ledger.Transfer(from.ID, to.ID, money.MustParse("USD", "99.00"), uniq("ref"), "")
	if _, _, err := s.CreateTransaction(ctx, key, b); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("err = %v, want ErrIdempotencyConflict", err)
	}
	if got := balance(t, s, ctx, to.ID); got != "10.00" {
		t.Fatalf("balance = %s, want 10.00", got)
	}
}

// A retry storm must settle on one transaction, not many, and must not
// surface as a duplicate reference error.
func TestConcurrentReplayOfOneKey(t *testing.T) {
	s, ctx := open(t)
	from := fund(t, s, ctx, "USD")
	to := user(t, s, ctx, "USD")

	key := uniq("idem")
	tx, err := ledger.Transfer(from.ID, to.ID, money.MustParse("USD", "12.00"), uniq("ref"), "retry storm")
	if err != nil {
		t.Fatal(err)
	}

	const n = 16
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		ids     = map[string]int{}
		replays int
		fail    []error
	)
	wg.Add(n)
	for i := 0; i < n; i++ {
		go func() {
			defer wg.Done()
			saved, replayed, err := s.CreateTransaction(ctx, key, tx)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				fail = append(fail, err)
				return
			}
			ids[saved.ID]++
			if replayed {
				replays++
			}
		}()
	}
	wg.Wait()

	if len(fail) > 0 {
		t.Fatalf("%d of %d calls failed, first: %v", len(fail), n, fail[0])
	}
	if len(ids) != 1 {
		t.Fatalf("got %d distinct transaction ids, want 1", len(ids))
	}
	if replays != n-1 {
		t.Errorf("replays = %d, want %d", replays, n-1)
	}
	if got := balance(t, s, ctx, to.ID); got != "12.00" {
		t.Fatalf("balance = %s, want 12.00", got)
	}
}

func TestCurrencyMismatchIsRejected(t *testing.T) {
	s, ctx := open(t)
	usd := fund(t, s, ctx, "USD")
	ngn := user(t, s, ctx, "NGN")

	tx := ledger.Transaction{
		Reference: uniq("ref"),
		Postings: []ledger.Posting{
			{AccountID: ngn.ID, Amount: money.MustParse("USD", "5.00")},
			{AccountID: usd.ID, Amount: money.MustParse("USD", "-5.00")},
		},
	}
	if _, _, err := s.CreateTransaction(ctx, "", tx); !errors.Is(err, ErrCurrencyMismatch) {
		t.Fatalf("err = %v, want ErrCurrencyMismatch", err)
	}
}

// The schema, not the Go code, must be what stops this. The test writes
// raw SQL with the same privileges the service has.
func TestUnbalancedInsertCannotCommit(t *testing.T) {
	s, ctx := open(t)
	from := fund(t, s, ctx, "USD")
	to := user(t, s, ctx, "USD")

	dbtx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dbtx.Rollback(ctx) }()

	var id string
	if err := dbtx.QueryRow(ctx,
		`INSERT INTO transactions (reference, narration) VALUES ($1, 'hand written') RETURNING id`,
		uniq("ref")).Scan(&id); err != nil {
		t.Fatal(err)
	}
	for _, leg := range []struct {
		account string
		minor   int64
	}{{to.ID, 10000}, {from.ID, -9999}} {
		if _, err := dbtx.Exec(ctx,
			`INSERT INTO postings (transaction_id, account_id, currency, amount_minor)
			 VALUES ($1, $2, 'USD', $3)`, id, leg.account, leg.minor); err != nil {
			t.Fatalf("insert leg: %v", err)
		}
	}

	err = dbtx.Commit(ctx)
	if err == nil {
		t.Fatal("an unbalanced transaction committed")
	}
	if !errors.Is(translate(err), ErrUnbalanced) {
		t.Fatalf("commit err = %v, want the balance trigger", err)
	}
}

func TestSinglePostingCannotCommit(t *testing.T) {
	s, ctx := open(t)
	to := user(t, s, ctx, "USD")

	dbtx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dbtx.Rollback(ctx) }()

	var id string
	if err := dbtx.QueryRow(ctx,
		`INSERT INTO transactions (narration) VALUES ('one leg') RETURNING id`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := dbtx.Exec(ctx,
		`INSERT INTO postings (transaction_id, account_id, currency, amount_minor)
		 VALUES ($1, $2, 'USD', 0)`, id, to.ID); err == nil {
		t.Fatal("a zero posting was accepted")
	}
}

func TestLonelyLegCannotCommit(t *testing.T) {
	s, ctx := open(t)
	to := user(t, s, ctx, "USD")

	dbtx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dbtx.Rollback(ctx) }()

	var id string
	if err := dbtx.QueryRow(ctx,
		`INSERT INTO transactions (narration) VALUES ('one leg') RETURNING id`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := dbtx.Exec(ctx,
		`INSERT INTO postings (transaction_id, account_id, currency, amount_minor)
		 VALUES ($1, $2, 'USD', 500)`, id, to.ID); err != nil {
		t.Fatalf("insert leg: %v", err)
	}

	if err := dbtx.Commit(ctx); err == nil {
		t.Fatal("a one-legged transaction committed")
	} else if !errors.Is(translate(err), ErrUnbalanced) {
		t.Fatalf("commit err = %v, want the balance trigger", err)
	}
}

func TestHistoryIsImmutable(t *testing.T) {
	s, ctx := open(t)
	from := fund(t, s, ctx, "USD")
	to := user(t, s, ctx, "USD")

	tx, _ := ledger.Transfer(from.ID, to.ID, money.MustParse("USD", "5.00"), uniq("ref"), "")
	saved, _, err := s.CreateTransaction(ctx, "", tx)
	if err != nil {
		t.Fatal(err)
	}

	for _, stmt := range []string{
		`UPDATE postings SET amount_minor = 1 WHERE transaction_id = $1`,
		`DELETE FROM postings WHERE transaction_id = $1`,
		`UPDATE transactions SET narration = 'edited' WHERE id = $1`,
		`DELETE FROM transactions WHERE id = $1`,
		`UPDATE accounts SET balance_minor = 999999 WHERE id = $1`,
	} {
		if _, err := s.pool.Exec(ctx, stmt, saved.ID); err == nil {
			t.Errorf("statement succeeded but must not: %s", stmt)
		}
	}

	if got := balance(t, s, ctx, to.ID); got != "5.00" {
		t.Fatalf("balance = %s after tamper attempts, want 5.00", got)
	}
}

func TestConcurrentTransfersAreExact(t *testing.T) {
	s, ctx := open(t)
	from := fund(t, s, ctx, "USD")
	to := user(t, s, ctx, "USD")

	const n = 200
	amount := money.MustParse("USD", "1.00")
	batch := uniq("soak")

	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		fail []error
	)
	wg.Add(n)
	for i := 0; i < n; i++ {
		go func(i int) {
			defer wg.Done()
			tx, err := ledger.Transfer(from.ID, to.ID, amount,
				fmt.Sprintf("%s-%03d", batch, i), "soak")
			if err == nil {
				_, _, err = s.CreateTransaction(ctx, "", tx)
			}
			if err != nil {
				mu.Lock()
				fail = append(fail, err)
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()

	if len(fail) > 0 {
		t.Fatalf("%d of %d transfers failed, first: %v", len(fail), n, fail[0])
	}
	if got := balance(t, s, ctx, to.ID); got != "200.00" {
		t.Errorf("destination = %s, want 200.00", got)
	}
	if got := balance(t, s, ctx, from.ID); got != "-200.00" {
		t.Errorf("source = %s, want -200.00", got)
	}
}
