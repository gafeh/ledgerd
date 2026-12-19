package money_test

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/gafeh/ledgerd/internal/money"
)

func TestParseAndString(t *testing.T) {
	cases := []struct {
		code, in  string
		wantMinor int64
		wantOut   string
	}{
		{"USD", "0", 0, "0.00"},
		{"USD", "10", 1000, "10.00"},
		{"USD", "10.5", 1050, "10.50"},
		{"USD", "10.05", 1005, "10.05"},
		{"USD", "-0.01", -1, "-0.01"},
		{"USD", "+3.00", 300, "3.00"},
		{"USD", ".5", 50, "0.50"},
		{"USD", "1.500", 150, "1.50"},
		{"USD", "0007.25", 725, "7.25"},
		{"JPY", "1200", 1200, "1200"},
		{"JPY", "1200.00", 1200, "1200"},
		{"KWD", "1.005", 1005, "1.005"},
		{"BTC", "0.00000001", 1, "0.00000001"},
		{"usd", "2.34", 234, "2.34"},
	}
	for _, c := range cases {
		got, err := money.Parse(c.code, c.in)
		if err != nil {
			t.Fatalf("Parse(%q,%q): %v", c.code, c.in, err)
		}
		if got.Minor() != c.wantMinor {
			t.Errorf("Parse(%q,%q) minor = %d, want %d", c.code, c.in, got.Minor(), c.wantMinor)
		}
		if got.String() != c.wantOut {
			t.Errorf("Parse(%q,%q).String() = %q, want %q", c.code, c.in, got.String(), c.wantOut)
		}
	}
}

func TestParseRejects(t *testing.T) {
	cases := []struct {
		code, in string
		want     error
	}{
		{"USD", "", money.ErrBadFormat},
		{"USD", "-", money.ErrBadFormat},
		{"USD", "1.2.3", money.ErrBadFormat},
		{"USD", "abc", money.ErrBadFormat},
		{"USD", "1,000.00", money.ErrBadFormat},
		{"USD", "1.005", money.ErrTooPrecise},
		{"JPY", "1200.50", money.ErrTooPrecise},
		{"USD", "99999999999999999999", money.ErrOverflow},
		{"XYZ", "1.00", money.ErrUnknownCurrency},
	}
	for _, c := range cases {
		_, err := money.Parse(c.code, c.in)
		if !errors.Is(err, c.want) {
			t.Errorf("Parse(%q,%q) err = %v, want %v", c.code, c.in, err, c.want)
		}
	}
}

func TestArithmetic(t *testing.T) {
	a := money.MustParse("USD", "10.10")
	b := money.MustParse("USD", "0.90")

	sum, err := a.Add(b)
	if err != nil {
		t.Fatal(err)
	}
	if sum.String() != "11.00" {
		t.Errorf("Add = %q, want 11.00", sum)
	}

	diff, err := a.Sub(b)
	if err != nil {
		t.Fatal(err)
	}
	if diff.String() != "9.20" {
		t.Errorf("Sub = %q, want 9.20", diff)
	}

	if _, err := a.Add(money.MustParse("NGN", "1.00")); !errors.Is(err, money.ErrCurrencyMismatch) {
		t.Errorf("cross-currency Add err = %v, want ErrCurrencyMismatch", err)
	}
}

func TestNoRoundingDrift(t *testing.T) {
	// The classic float failure: 0.1 added ten times.
	total := money.MustParse("USD", "0.00")
	for i := 0; i < 10; i++ {
		var err error
		total, err = total.Add(money.MustParse("USD", "0.10"))
		if err != nil {
			t.Fatal(err)
		}
	}
	if total.String() != "1.00" {
		t.Fatalf("ten times 0.10 = %q, want 1.00", total)
	}
	if total.Minor() != 100 {
		t.Fatalf("minor = %d, want 100", total.Minor())
	}
}

func TestOverflow(t *testing.T) {
	big, err := money.FromMinor("USD", 9223372036854775807)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := big.Add(money.MustParse("USD", "0.01")); !errors.Is(err, money.ErrOverflow) {
		t.Errorf("overflow Add err = %v, want ErrOverflow", err)
	}
}

func TestJSONRoundTrip(t *testing.T) {
	in := money.MustParse("NGN", "15000.75")
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != `{"amount":"15000.75","currency":"NGN"}` {
		t.Fatalf("marshal = %s", b)
	}
	var out money.Amount
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	if out.Minor() != in.Minor() || out.CurrencyCode() != in.CurrencyCode() {
		t.Fatalf("round trip = %v %s", out.Minor(), out.CurrencyCode())
	}
}

func TestJSONRejectsOverprecision(t *testing.T) {
	var out money.Amount
	err := json.Unmarshal([]byte(`{"amount":"1.005","currency":"USD"}`), &out)
	if !errors.Is(err, money.ErrTooPrecise) {
		t.Fatalf("err = %v, want ErrTooPrecise", err)
	}
}
