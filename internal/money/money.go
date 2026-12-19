// Package money provides exact fixed-point amounts for ledger use.
//
// An Amount is stored as an int64 count of the currency's minor unit
// (cents for USD, kobo for NGN, satoshi for BTC) together with the
// currency that fixes the scale. There is no floating point anywhere in
// this package and no arithmetic between different currencies.
package money

import (
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"
)

var (
	ErrUnknownCurrency  = errors.New("money: unknown currency")
	ErrCurrencyMismatch = errors.New("money: currency mismatch")
	ErrBadFormat        = errors.New("money: malformed amount")
	ErrTooPrecise       = errors.New("money: more precision than the currency allows")
	ErrOverflow         = errors.New("money: amount out of range")
)

// Currency is a currency code and the number of decimal places it uses.
type Currency struct {
	Code  string
	Scale int
}

var registry = map[string]Currency{
	"USD": {"USD", 2},
	"EUR": {"EUR", 2},
	"GBP": {"GBP", 2},
	"NGN": {"NGN", 2},
	"KES": {"KES", 2},
	"ZAR": {"ZAR", 2},
	"JPY": {"JPY", 0},
	"KWD": {"KWD", 3},
	"BTC": {"BTC", 8},
}

// Lookup returns the currency for an upper-case code.
func Lookup(code string) (Currency, error) {
	c, ok := registry[strings.ToUpper(strings.TrimSpace(code))]
	if !ok {
		return Currency{}, ErrUnknownCurrency
	}
	return c, nil
}

// Codes returns every supported currency code.
func Codes() []string {
	out := make([]string, 0, len(registry))
	for code := range registry {
		out = append(out, code)
	}
	return out
}

// Amount is an exact monetary value in a single currency.
// The zero Amount has no currency and is only useful as a starting point
// for Zero or as a sentinel.
type Amount struct {
	minor    int64
	currency Currency
}

// Zero returns a zero amount in the given currency.
func Zero(code string) (Amount, error) {
	c, err := Lookup(code)
	if err != nil {
		return Amount{}, err
	}
	return Amount{currency: c}, nil
}

// FromMinor builds an amount directly from a count of minor units.
// This is the constructor the database layer uses.
func FromMinor(code string, minor int64) (Amount, error) {
	c, err := Lookup(code)
	if err != nil {
		return Amount{}, err
	}
	return Amount{minor: minor, currency: c}, nil
}

// Parse reads a decimal string such as "10", "-0.05" or "1234.56".
// Precision beyond the currency's scale is rejected unless the extra
// digits are zeros.
func Parse(code, s string) (Amount, error) {
	c, err := Lookup(code)
	if err != nil {
		return Amount{}, err
	}

	s = strings.TrimSpace(s)
	if s == "" {
		return Amount{}, ErrBadFormat
	}

	neg := false
	switch s[0] {
	case '-':
		neg, s = true, s[1:]
	case '+':
		s = s[1:]
	}
	if s == "" {
		return Amount{}, ErrBadFormat
	}

	intPart, fracPart := s, ""
	if i := strings.IndexByte(s, '.'); i >= 0 {
		intPart, fracPart = s[:i], s[i+1:]
		if strings.ContainsRune(fracPart, '.') {
			return Amount{}, ErrBadFormat
		}
	}
	if intPart == "" && fracPart == "" {
		return Amount{}, ErrBadFormat
	}
	if !allDigits(intPart) || !allDigits(fracPart) {
		return Amount{}, ErrBadFormat
	}

	if len(fracPart) > c.Scale {
		if strings.Trim(fracPart[c.Scale:], "0") != "" {
			return Amount{}, ErrTooPrecise
		}
		fracPart = fracPart[:c.Scale]
	}
	for len(fracPart) < c.Scale {
		fracPart += "0"
	}

	digits := strings.TrimLeft(intPart+fracPart, "0")
	if digits == "" {
		digits = "0"
	}
	minor, err := strconv.ParseInt(digits, 10, 64)
	if err != nil {
		return Amount{}, ErrOverflow
	}
	if neg {
		minor = -minor
	}
	return Amount{minor: minor, currency: c}, nil
}

// MustParse is Parse with a panic on failure. Tests and seed data only.
func MustParse(code, s string) Amount {
	a, err := Parse(code, s)
	if err != nil {
		panic(err)
	}
	return a
}

func allDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// Minor returns the raw count of minor units.
func (a Amount) Minor() int64 { return a.minor }

// CurrencyCode returns the currency code, or the empty string for the
// zero Amount.
func (a Amount) CurrencyCode() string { return a.currency.Code }

// Scale returns the number of decimal places the currency uses.
func (a Amount) Scale() int { return a.currency.Scale }

// IsZero reports whether the value is exactly zero.
func (a Amount) IsZero() bool { return a.minor == 0 }

// IsNegative reports whether the value is below zero.
func (a Amount) IsNegative() bool { return a.minor < 0 }

// Sign returns -1, 0 or 1.
func (a Amount) Sign() int {
	switch {
	case a.minor < 0:
		return -1
	case a.minor > 0:
		return 1
	default:
		return 0
	}
}

// Add returns a+b. Both operands must share a currency.
func (a Amount) Add(b Amount) (Amount, error) {
	if a.currency.Code != b.currency.Code {
		return Amount{}, ErrCurrencyMismatch
	}
	sum := a.minor + b.minor
	if (a.minor > 0 && b.minor > 0 && sum < 0) || (a.minor < 0 && b.minor < 0 && sum >= 0) {
		return Amount{}, ErrOverflow
	}
	return Amount{minor: sum, currency: a.currency}, nil
}

// Sub returns a-b. Both operands must share a currency.
func (a Amount) Sub(b Amount) (Amount, error) {
	nb, err := b.Neg()
	if err != nil {
		return Amount{}, err
	}
	return a.Add(nb)
}

// Neg returns -a.
func (a Amount) Neg() (Amount, error) {
	if a.minor == math.MinInt64 {
		return Amount{}, ErrOverflow
	}
	return Amount{minor: -a.minor, currency: a.currency}, nil
}

// Abs returns the magnitude of a.
func (a Amount) Abs() (Amount, error) {
	if a.minor >= 0 {
		return a, nil
	}
	return a.Neg()
}

// Cmp compares two amounts of the same currency.
func (a Amount) Cmp(b Amount) (int, error) {
	if a.currency.Code != b.currency.Code {
		return 0, ErrCurrencyMismatch
	}
	switch {
	case a.minor < b.minor:
		return -1, nil
	case a.minor > b.minor:
		return 1, nil
	default:
		return 0, nil
	}
}

// String renders the amount as a plain decimal with exactly Scale
// decimal places and no currency code.
func (a Amount) String() string {
	if a.currency.Code == "" {
		return "0"
	}
	neg := a.minor < 0
	var u uint64
	if neg {
		u = uint64(-(a.minor + 1)) + 1
	} else {
		u = uint64(a.minor)
	}
	s := strconv.FormatUint(u, 10)
	if sc := a.currency.Scale; sc > 0 {
		for len(s) <= sc {
			s = "0" + s
		}
		s = s[:len(s)-sc] + "." + s[len(s)-sc:]
	}
	if neg {
		s = "-" + s
	}
	return s
}

type wire struct {
	Amount   string `json:"amount"`
	Currency string `json:"currency"`
}

// MarshalJSON emits {"amount":"10.00","currency":"USD"}.
func (a Amount) MarshalJSON() ([]byte, error) {
	return json.Marshal(wire{Amount: a.String(), Currency: a.currency.Code})
}

// UnmarshalJSON parses the same shape and validates precision.
func (a *Amount) UnmarshalJSON(b []byte) error {
	var w wire
	if err := json.Unmarshal(b, &w); err != nil {
		return err
	}
	parsed, err := Parse(w.Currency, w.Amount)
	if err != nil {
		return err
	}
	*a = parsed
	return nil
}
