// Package store persists the ledger in Postgres. Every invariant it
// relies on is also enforced by the schema, so a direct SQL client with
// the application role cannot corrupt the books.
package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/gafeh/ledgerd/internal/ledger"
	"github.com/gafeh/ledgerd/internal/money"
)

var (
	ErrAccountNotFound     = errors.New("store: account not found")
	ErrTransactionNotFound = errors.New("store: transaction not found")
	ErrInsufficientFunds   = errors.New("store: insufficient funds")
	ErrUnbalanced          = errors.New("store: transaction does not balance")
	ErrInvalidAccountType  = errors.New("store: unknown account type")
	ErrCurrencyMismatch    = errors.New("store: posting currency does not match the account")
	ErrDuplicateReference  = errors.New("store: reference already used")
	ErrDuplicateName       = errors.New("store: account name already used")
	ErrIdempotencyConflict = errors.New("store: idempotency key reused with a different request")
	ErrImmutable           = errors.New("store: ledger history is immutable")
)

// Store is a handle on the ledger database.
type Store struct {
	pool *pgxpool.Pool
}

// Open connects and verifies the connection.
func Open(ctx context.Context, dsn string) (*Store, error) {
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	return &Store{pool: pool}, nil
}

// Close releases the pool.
func (s *Store) Close() { s.pool.Close() }

// CreateAccount inserts an account. The balance always starts at zero;
// the application role has no privilege to say otherwise.
func (s *Store) CreateAccount(ctx context.Context, name string, kind ledger.AccountType, currency string, allowNegative bool) (ledger.Account, error) {
	if !kind.Valid() {
		return ledger.Account{}, fmt.Errorf("%w: %q", ErrInvalidAccountType, kind)
	}
	if _, err := money.Lookup(currency); err != nil {
		return ledger.Account{}, err
	}

	var a ledger.Account
	err := s.pool.QueryRow(ctx, `
		INSERT INTO accounts (name, type, currency, allow_negative)
		VALUES ($1, $2, upper($3), $4)
		RETURNING id, name, type, currency, created_at`,
		strings.TrimSpace(name), string(kind), currency, allowNegative,
	).Scan(&a.ID, &a.Name, &a.Type, &a.Currency, &a.CreatedAt)
	if err != nil {
		return ledger.Account{}, translate(err)
	}
	return a, nil
}

// Balance holds an account and its current balance.
type Balance struct {
	Account ledger.Account `json:"account"`
	Amount  money.Amount   `json:"balance"`
}

// GetAccount reads one account with its balance.
func (s *Store) GetAccount(ctx context.Context, id string) (Balance, error) {
	var (
		b     Balance
		minor int64
	)
	err := s.pool.QueryRow(ctx, `
		SELECT id, name, type, currency, balance_minor, created_at
		  FROM accounts WHERE id = $1`, id,
	).Scan(&b.Account.ID, &b.Account.Name, &b.Account.Type, &b.Account.Currency, &minor, &b.Account.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Balance{}, ErrAccountNotFound
	}
	if err != nil {
		return Balance{}, translate(err)
	}
	amt, err := money.FromMinor(b.Account.Currency, minor)
	if err != nil {
		return Balance{}, err
	}
	b.Amount = amt
	return b, nil
}

// ListAccounts returns every account with its balance, oldest first.
func (s *Store) ListAccounts(ctx context.Context) ([]Balance, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, name, type, currency, balance_minor, created_at
		  FROM accounts ORDER BY created_at, name`)
	if err != nil {
		return nil, translate(err)
	}
	defer rows.Close()

	var out []Balance
	for rows.Next() {
		var (
			b     Balance
			minor int64
		)
		if err := rows.Scan(&b.Account.ID, &b.Account.Name, &b.Account.Type,
			&b.Account.Currency, &minor, &b.Account.CreatedAt); err != nil {
			return nil, err
		}
		amt, err := money.FromMinor(b.Account.Currency, minor)
		if err != nil {
			return nil, err
		}
		b.Amount = amt
		out = append(out, b)
	}
	return out, rows.Err()
}

// Fingerprint is the canonical hash of a transaction request, used to
// detect an idempotency key replayed with different content.
func Fingerprint(tx ledger.Transaction) string {
	legs := make([]string, 0, len(tx.Postings))
	for _, p := range tx.Postings {
		legs = append(legs, fmt.Sprintf("%s:%s:%d", p.AccountID, p.Amount.CurrencyCode(), p.Amount.Minor()))
	}
	sort.Strings(legs)
	sum := sha256.Sum256([]byte(tx.Reference + "|" + strings.Join(legs, ";")))
	return hex.EncodeToString(sum[:])
}

// CreateTransaction writes a transaction and its postings atomically.
// When key is non-empty the write is idempotent: a repeat of the same
// key returns the original transaction and replayed = true.
//
// The idempotency key is claimed before anything else, so a duplicate
// request never reaches the unique reference index, and a concurrent
// duplicate blocks on the key row until the first writer commits. The
// foreign key from idempotency_keys to transactions is deferred for
// exactly this reason.
func (s *Store) CreateTransaction(ctx context.Context, key string, in ledger.Transaction) (ledger.Transaction, bool, error) {
	if err := in.Validate(); err != nil {
		return ledger.Transaction{}, false, err
	}

	dbtx, err := s.pool.Begin(ctx)
	if err != nil {
		return ledger.Transaction{}, false, err
	}
	defer func() { _ = dbtx.Rollback(ctx) }()

	var id string
	if err := dbtx.QueryRow(ctx, `SELECT gen_random_uuid()`).Scan(&id); err != nil {
		return ledger.Transaction{}, false, translate(err)
	}

	if key != "" {
		_, err = dbtx.Exec(ctx, `
			INSERT INTO idempotency_keys (key, request_fingerprint, transaction_id)
			VALUES ($1, $2, $3)`, key, Fingerprint(in), id)
		if isUniqueViolation(err, "idempotency_keys_pkey") {
			_ = dbtx.Rollback(ctx)
			return s.replay(ctx, key, in)
		}
		if err != nil {
			return ledger.Transaction{}, false, translate(err)
		}
	}

	var reference *string
	if r := strings.TrimSpace(in.Reference); r != "" {
		reference = &r
	}
	if _, err := dbtx.Exec(ctx, `
		INSERT INTO transactions (id, reference, narration)
		VALUES ($1, $2, $3)`, id, reference, in.Narration); err != nil {
		return ledger.Transaction{}, false, translate(err)
	}

	for _, p := range in.Postings {
		if _, err := dbtx.Exec(ctx, `
			INSERT INTO postings (transaction_id, account_id, currency, amount_minor)
			VALUES ($1, $2, $3, $4)`,
			id, p.AccountID, p.Amount.CurrencyCode(), p.Amount.Minor()); err != nil {
			return ledger.Transaction{}, false, translate(err)
		}
	}

	// The deferred balance trigger and the deferred foreign key both
	// fire here.
	if err := dbtx.Commit(ctx); err != nil {
		return ledger.Transaction{}, false, translate(err)
	}

	out, err := s.GetTransaction(ctx, id)
	return out, false, err
}

func (s *Store) replay(ctx context.Context, key string, in ledger.Transaction) (ledger.Transaction, bool, error) {
	var (
		storedID          string
		storedFingerprint string
	)
	err := s.pool.QueryRow(ctx, `
		SELECT transaction_id, request_fingerprint
		  FROM idempotency_keys WHERE key = $1`, key,
	).Scan(&storedID, &storedFingerprint)
	if err != nil {
		return ledger.Transaction{}, false, translate(err)
	}
	if storedFingerprint != Fingerprint(in) {
		return ledger.Transaction{}, false, ErrIdempotencyConflict
	}
	out, err := s.GetTransaction(ctx, storedID)
	return out, true, err
}

// GetTransaction reads a transaction and its postings.
func (s *Store) GetTransaction(ctx context.Context, id string) (ledger.Transaction, error) {
	var (
		out       ledger.Transaction
		reference *string
	)
	err := s.pool.QueryRow(ctx, `
		SELECT id, reference, narration, created_at
		  FROM transactions WHERE id = $1`, id,
	).Scan(&out.ID, &reference, &out.Narration, &out.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return ledger.Transaction{}, ErrTransactionNotFound
	}
	if err != nil {
		return ledger.Transaction{}, translate(err)
	}
	if reference != nil {
		out.Reference = *reference
	}

	rows, err := s.pool.Query(ctx, `
		SELECT account_id, currency, amount_minor
		  FROM postings WHERE transaction_id = $1 ORDER BY id`, id)
	if err != nil {
		return ledger.Transaction{}, translate(err)
	}
	defer rows.Close()

	for rows.Next() {
		var (
			accountID string
			currency  string
			minor     int64
		)
		if err := rows.Scan(&accountID, &currency, &minor); err != nil {
			return ledger.Transaction{}, err
		}
		amt, err := money.FromMinor(currency, minor)
		if err != nil {
			return ledger.Transaction{}, err
		}
		out.Postings = append(out.Postings, ledger.Posting{AccountID: accountID, Amount: amt})
	}
	return out, rows.Err()
}

func isUniqueViolation(err error, constraint string) bool {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return false
	}
	return pgErr.Code == "23505" && (constraint == "" || pgErr.ConstraintName == constraint)
}

// translate maps Postgres errors onto the package's sentinel errors so
// callers never have to read SQLSTATE codes.
func translate(err error) error {
	if err == nil {
		return nil
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return err
	}

	switch {
	case strings.Contains(pgErr.Message, "insufficient funds"):
		return fmt.Errorf("%w: %s", ErrInsufficientFunds, pgErr.Message)
	case strings.Contains(pgErr.Message, "does not balance"),
		strings.Contains(pgErr.Message, "at least 2 are required"):
		return fmt.Errorf("%w: %s", ErrUnbalanced, pgErr.Message)
	case strings.Contains(pgErr.Message, "entries are immutable"):
		return fmt.Errorf("%w: %s", ErrImmutable, pgErr.Message)
	}

	switch pgErr.Code {
	case "23505":
		switch pgErr.ConstraintName {
		case "transactions_reference_key":
			return ErrDuplicateReference
		case "accounts_name_key":
			return ErrDuplicateName
		}
	case "23503":
		if strings.Contains(pgErr.ConstraintName, "postings_account_id") {
			return fmt.Errorf("%w (or the account does not exist)", ErrCurrencyMismatch)
		}
	}
	return err
}

// Entry is one posting as it appears on an account statement, with the
// account's running balance as of that posting.
type Entry struct {
	PostingID      int64        `json:"posting_id"`
	TransactionID  string       `json:"transaction_id"`
	Reference      string       `json:"reference,omitempty"`
	Narration      string       `json:"narration,omitempty"`
	Amount         money.Amount `json:"amount"`
	RunningBalance money.Amount `json:"running_balance"`
	CreatedAt      time.Time    `json:"created_at"`
}

// ListEntries returns the most recent postings for an account, newest
// first, each carrying the running balance computed from history. The
// running balance is derived in SQL from the postings themselves, so it
// is an independent check on accounts.balance_minor.
func (s *Store) ListEntries(ctx context.Context, accountID string, limit int) ([]Entry, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	if _, err := s.GetAccount(ctx, accountID); err != nil {
		return nil, err
	}

	rows, err := s.pool.Query(ctx, `
		SELECT id, transaction_id, reference, narration, currency, amount_minor, running_minor, created_at
		  FROM (
			SELECT p.id,
			       p.transaction_id,
			       t.reference,
			       t.narration,
			       p.currency,
			       p.amount_minor,
			       sum(p.amount_minor) OVER (ORDER BY p.id) AS running_minor,
			       p.created_at
			  FROM postings p
			  JOIN transactions t ON t.id = p.transaction_id
			 WHERE p.account_id = $1
		  ) e
		 ORDER BY e.id DESC
		 LIMIT $2`, accountID, limit)
	if err != nil {
		return nil, translate(err)
	}
	defer rows.Close()

	out := []Entry{}
	for rows.Next() {
		var (
			e            Entry
			reference    *string
			currency     string
			amountMinor  int64
			runningMinor int64
		)
		if err := rows.Scan(&e.PostingID, &e.TransactionID, &reference, &e.Narration,
			&currency, &amountMinor, &runningMinor, &e.CreatedAt); err != nil {
			return nil, err
		}
		if reference != nil {
			e.Reference = *reference
		}
		if e.Amount, err = money.FromMinor(currency, amountMinor); err != nil {
			return nil, err
		}
		if e.RunningBalance, err = money.FromMinor(currency, runningMinor); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// Ping reports whether the database is reachable.
func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

// ListTransactions returns the most recent transactions with their
// postings, newest first. It powers the journal view.
func (s *Store) ListTransactions(ctx context.Context, limit int) ([]ledger.Transaction, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}

	rows, err := s.pool.Query(ctx, `
		SELECT id, reference, narration, created_at
		  FROM transactions
		 ORDER BY created_at DESC, id DESC
		 LIMIT $1`, limit)
	if err != nil {
		return nil, translate(err)
	}

	out := []ledger.Transaction{}
	index := map[string]int{}
	ids := []string{}
	for rows.Next() {
		var (
			tx        ledger.Transaction
			reference *string
		)
		if err := rows.Scan(&tx.ID, &reference, &tx.Narration, &tx.CreatedAt); err != nil {
			rows.Close()
			return nil, err
		}
		if reference != nil {
			tx.Reference = *reference
		}
		tx.Postings = []ledger.Posting{}
		index[tx.ID] = len(out)
		ids = append(ids, tx.ID)
		out = append(out, tx)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return out, nil
	}

	rows, err = s.pool.Query(ctx, `
		SELECT transaction_id, account_id, currency, amount_minor
		  FROM postings
		 WHERE transaction_id = ANY($1::uuid[])
		 ORDER BY id`, ids)
	if err != nil {
		return nil, translate(err)
	}
	defer rows.Close()

	for rows.Next() {
		var (
			txID      string
			accountID string
			currency  string
			minor     int64
		)
		if err := rows.Scan(&txID, &accountID, &currency, &minor); err != nil {
			return nil, err
		}
		amt, err := money.FromMinor(currency, minor)
		if err != nil {
			return nil, err
		}
		i, ok := index[txID]
		if !ok {
			continue
		}
		out[i].Postings = append(out[i].Postings, ledger.Posting{AccountID: accountID, Amount: amt})
	}
	return out, rows.Err()
}
