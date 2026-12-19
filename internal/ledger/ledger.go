// Package ledger holds the double-entry domain model: accounts,
// postings and the balance invariant. It has no knowledge of storage or
// transport.
package ledger

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/gafeh/ledgerd/internal/money"
)

// AccountType follows the standard chart-of-accounts classes.
type AccountType string

const (
	Asset     AccountType = "asset"
	Liability AccountType = "liability"
	Equity    AccountType = "equity"
	Revenue   AccountType = "revenue"
	Expense   AccountType = "expense"
)

// Normal reports whether a positive (debit) balance is the normal state
// for this class of account.
func (t AccountType) Normal() bool {
	return t == Asset || t == Expense
}

// Valid reports whether the type is one of the five known classes.
func (t AccountType) Valid() bool {
	switch t {
	case Asset, Liability, Equity, Revenue, Expense:
		return true
	}
	return false
}

// Account is a named bucket in a single currency.
type Account struct {
	ID        string      `json:"id"`
	Name      string      `json:"name"`
	Type      AccountType `json:"type"`
	Currency  string      `json:"currency"`
	CreatedAt time.Time   `json:"created_at"`
}

// Posting is one leg of a transaction. A positive amount is a debit and
// a negative amount is a credit.
type Posting struct {
	AccountID string       `json:"account_id"`
	Amount    money.Amount `json:"amount"`
}

// IsDebit reports whether the posting increases a debit-normal account.
func (p Posting) IsDebit() bool { return p.Amount.Sign() > 0 }

// Transaction is an immutable group of postings that must net to zero
// in every currency it touches.
type Transaction struct {
	ID        string    `json:"id"`
	Reference string    `json:"reference"`
	Narration string    `json:"narration"`
	Postings  []Posting `json:"postings"`
	CreatedAt time.Time `json:"created_at"`
}

var (
	ErrTooFewPostings = errors.New("ledger: a transaction needs at least two postings")
	ErrZeroPosting    = errors.New("ledger: a posting may not be zero")
	ErrMissingAccount = errors.New("ledger: a posting needs an account id")
	ErrNoCurrency     = errors.New("ledger: a posting needs a currency")
)

// UnbalancedError reports the leftover amount per currency when the
// postings do not net to zero.
type UnbalancedError struct {
	Residuals map[string]string
}

func (e *UnbalancedError) Error() string {
	keys := make([]string, 0, len(e.Residuals))
	for k := range e.Residuals {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s %s", e.Residuals[k], k))
	}
	return "ledger: postings do not balance, residual " + strings.Join(parts, ", ")
}

// Validate checks everything that can be known without reading storage:
// posting count, non-zero legs, account references and the per-currency
// balance invariant. It does not verify that the accounts exist or that
// a posting's currency matches its account.
func (t Transaction) Validate() error {
	if len(t.Postings) < 2 {
		return ErrTooFewPostings
	}

	totals := make(map[string]money.Amount, 2)
	for i, p := range t.Postings {
		if strings.TrimSpace(p.AccountID) == "" {
			return fmt.Errorf("posting %d: %w", i, ErrMissingAccount)
		}
		code := p.Amount.CurrencyCode()
		if code == "" {
			return fmt.Errorf("posting %d: %w", i, ErrNoCurrency)
		}
		if p.Amount.IsZero() {
			return fmt.Errorf("posting %d: %w", i, ErrZeroPosting)
		}

		running, ok := totals[code]
		if !ok {
			zero, err := money.Zero(code)
			if err != nil {
				return fmt.Errorf("posting %d: %w", i, err)
			}
			running = zero
		}
		sum, err := running.Add(p.Amount)
		if err != nil {
			return fmt.Errorf("posting %d: %w", i, err)
		}
		totals[code] = sum
	}

	residuals := make(map[string]string)
	for code, total := range totals {
		if !total.IsZero() {
			residuals[code] = total.String()
		}
	}
	if len(residuals) > 0 {
		return &UnbalancedError{Residuals: residuals}
	}
	return nil
}

// Currencies lists every currency the transaction touches, sorted.
func (t Transaction) Currencies() []string {
	seen := make(map[string]struct{}, 2)
	for _, p := range t.Postings {
		seen[p.Amount.CurrencyCode()] = struct{}{}
	}
	out := make([]string, 0, len(seen))
	for code := range seen {
		out = append(out, code)
	}
	sort.Strings(out)
	return out
}

// Transfer builds the common two-leg transaction: debit the destination,
// credit the source.
func Transfer(fromAccountID, toAccountID string, amount money.Amount, reference, narration string) (Transaction, error) {
	if amount.Sign() <= 0 {
		return Transaction{}, fmt.Errorf("ledger: transfer amount must be positive, got %s", amount)
	}
	credit, err := amount.Neg()
	if err != nil {
		return Transaction{}, err
	}
	tx := Transaction{
		Reference: reference,
		Narration: narration,
		Postings: []Posting{
			{AccountID: toAccountID, Amount: amount},
			{AccountID: fromAccountID, Amount: credit},
		},
	}
	if err := tx.Validate(); err != nil {
		return Transaction{}, err
	}
	return tx, nil
}
