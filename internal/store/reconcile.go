package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/gafeh/ledgerd/internal/ledger"
	"github.com/gafeh/ledgerd/internal/money"
)

// CurrencyTotal is a signed total for one currency.
type CurrencyTotal struct {
	Currency string       `json:"currency"`
	Total    money.Amount `json:"total"`
}

// AccountDrift reports an account whose stored balance disagrees with
// the sum of its postings.
type AccountDrift struct {
	AccountID  string       `json:"account_id"`
	Name       string       `json:"name"`
	Stored     money.Amount `json:"stored_balance"`
	Computed   money.Amount `json:"computed_balance"`
	Difference money.Amount `json:"difference"`
}

// TransactionResidual reports a transaction that fails the double-entry
// rule. The Phase 2 constraint trigger should make this unreachable.
type TransactionResidual struct {
	TransactionID string       `json:"transaction_id"`
	Currency      string       `json:"currency"`
	Residual      money.Amount `json:"residual"`
	LegCount      int          `json:"leg_count"`
}

// Reconciliation is the proof that the books balance, or the evidence
// that they do not.
type Reconciliation struct {
	CheckedAt              time.Time             `json:"checked_at"`
	TookMS                 int64                 `json:"took_ms"`
	AccountCount           int                   `json:"account_count"`
	TransactionCount       int                   `json:"transaction_count"`
	PostingCount           int                   `json:"posting_count"`
	Residuals              []CurrencyTotal       `json:"residuals"`
	BalanceDrift           []AccountDrift        `json:"balance_drift"`
	UnbalancedTransactions []TransactionResidual `json:"unbalanced_transactions"`
	Balanced               bool                  `json:"balanced"`
}

// Reconcile recomputes every balance from the postings and checks the
// three ledger invariants. It runs in a REPEATABLE READ read-only
// transaction so concurrent transfers cannot make a healthy ledger look
// broken: every query sees the same snapshot.
func (s *Store) Reconcile(ctx context.Context) (Reconciliation, error) {
	started := time.Now()
	rec := Reconciliation{
		CheckedAt:              started.UTC(),
		Residuals:              []CurrencyTotal{},
		BalanceDrift:           []AccountDrift{},
		UnbalancedTransactions: []TransactionResidual{},
	}

	dbtx, err := s.pool.BeginTx(ctx, pgx.TxOptions{
		IsoLevel:   pgx.RepeatableRead,
		AccessMode: pgx.ReadOnly,
	})
	if err != nil {
		return rec, err
	}
	defer func() { _ = dbtx.Rollback(ctx) }()

	err = dbtx.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM accounts),
		       (SELECT count(*) FROM transactions),
		       (SELECT count(*) FROM postings)`,
	).Scan(&rec.AccountCount, &rec.TransactionCount, &rec.PostingCount)
	if err != nil {
		return rec, translate(err)
	}

	// 1. Every currency must net to zero across the whole ledger.
	rows, err := dbtx.Query(ctx, `
		SELECT currency, sum(amount_minor)
		  FROM postings GROUP BY currency ORDER BY currency`)
	if err != nil {
		return rec, translate(err)
	}
	for rows.Next() {
		var (
			currency string
			total    int64
		)
		if err := rows.Scan(&currency, &total); err != nil {
			rows.Close()
			return rec, err
		}
		amt, err := money.FromMinor(currency, total)
		if err != nil {
			rows.Close()
			return rec, err
		}
		rec.Residuals = append(rec.Residuals, CurrencyTotal{Currency: currency, Total: amt})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return rec, err
	}

	// 2. The stored balance must equal the sum of the account's postings.
	rows, err = dbtx.Query(ctx, `
		SELECT a.id, a.name, a.currency, a.balance_minor, COALESCE(p.total, 0)
		  FROM accounts a
		  LEFT JOIN (
			SELECT account_id, sum(amount_minor) AS total
			  FROM postings GROUP BY account_id
		  ) p ON p.account_id = a.id
		 WHERE a.balance_minor <> COALESCE(p.total, 0)
		 ORDER BY a.name`)
	if err != nil {
		return rec, translate(err)
	}
	for rows.Next() {
		var (
			d        AccountDrift
			currency string
			stored   int64
			computed int64
		)
		if err := rows.Scan(&d.AccountID, &d.Name, &currency, &stored, &computed); err != nil {
			rows.Close()
			return rec, err
		}
		if d.Stored, err = money.FromMinor(currency, stored); err != nil {
			rows.Close()
			return rec, err
		}
		if d.Computed, err = money.FromMinor(currency, computed); err != nil {
			rows.Close()
			return rec, err
		}
		if d.Difference, err = money.FromMinor(currency, stored-computed); err != nil {
			rows.Close()
			return rec, err
		}
		rec.BalanceDrift = append(rec.BalanceDrift, d)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return rec, err
	}

	// 3. No transaction may carry a residual or stand on fewer than two legs.
	rows, err = dbtx.Query(ctx, `
		SELECT transaction_id, currency, sum(amount_minor), count(*)
		  FROM postings
		 GROUP BY transaction_id, currency
		HAVING sum(amount_minor) <> 0 OR count(*) < 2
		 ORDER BY transaction_id`)
	if err != nil {
		return rec, translate(err)
	}
	for rows.Next() {
		var (
			t        TransactionResidual
			currency string
			residual int64
		)
		if err := rows.Scan(&t.TransactionID, &currency, &residual, &t.LegCount); err != nil {
			rows.Close()
			return rec, err
		}
		t.Currency = currency
		if t.Residual, err = money.FromMinor(currency, residual); err != nil {
			rows.Close()
			return rec, err
		}
		rec.UnbalancedTransactions = append(rec.UnbalancedTransactions, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return rec, err
	}

	rec.Balanced = len(rec.BalanceDrift) == 0 && len(rec.UnbalancedTransactions) == 0
	for _, r := range rec.Residuals {
		if !r.Total.IsZero() {
			rec.Balanced = false
		}
	}
	rec.TookMS = time.Since(started).Milliseconds()
	return rec, nil
}

// TrialBalanceRow is one currency and account-class line of the trial
// balance. Credits are reported as magnitudes, the way an accountant
// reads a credit column; Net stays signed.
type TrialBalanceRow struct {
	Currency string             `json:"currency"`
	Type     ledger.AccountType `json:"type"`
	Debits   money.Amount       `json:"debits"`
	Credits  money.Amount       `json:"credits"`
	Net      money.Amount       `json:"net"`
}

// TrialBalance summarises balances by currency and account class.
type TrialBalance struct {
	Rows     []TrialBalanceRow `json:"rows"`
	Totals   []CurrencyTotal   `json:"totals"`
	Balanced bool              `json:"balanced"`
}

// TrialBalance builds the trial balance from the stored balances. It is
// the readable companion to Reconcile, which does the proving.
func (s *Store) TrialBalance(ctx context.Context) (TrialBalance, error) {
	tb := TrialBalance{Rows: []TrialBalanceRow{}, Totals: []CurrencyTotal{}, Balanced: true}

	rows, err := s.pool.Query(ctx, `
		SELECT currency,
		       type,
		       COALESCE(sum(balance_minor) FILTER (WHERE balance_minor > 0), 0),
		       COALESCE(sum(balance_minor) FILTER (WHERE balance_minor < 0), 0),
		       COALESCE(sum(balance_minor), 0)
		  FROM accounts
		 GROUP BY currency, type
		 ORDER BY currency, type`)
	if err != nil {
		return tb, translate(err)
	}
	defer rows.Close()

	netByCurrency := map[string]int64{}
	order := []string{}
	for rows.Next() {
		var (
			r                    TrialBalanceRow
			currency             string
			kind                 string
			debits, credits, net int64
		)
		if err := rows.Scan(&currency, &kind, &debits, &credits, &net); err != nil {
			return tb, err
		}
		r.Currency = currency
		r.Type = ledger.AccountType(kind)
		if r.Debits, err = money.FromMinor(currency, debits); err != nil {
			return tb, err
		}
		if r.Credits, err = money.FromMinor(currency, -credits); err != nil {
			return tb, err
		}
		if r.Net, err = money.FromMinor(currency, net); err != nil {
			return tb, err
		}
		if _, seen := netByCurrency[currency]; !seen {
			order = append(order, currency)
		}
		netByCurrency[currency] += net
		tb.Rows = append(tb.Rows, r)
	}
	if err := rows.Err(); err != nil {
		return tb, err
	}

	for _, currency := range order {
		amt, err := money.FromMinor(currency, netByCurrency[currency])
		if err != nil {
			return tb, err
		}
		if !amt.IsZero() {
			tb.Balanced = false
		}
		tb.Totals = append(tb.Totals, CurrencyTotal{Currency: currency, Total: amt})
	}
	return tb, nil
}
