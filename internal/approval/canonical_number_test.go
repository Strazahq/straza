package approval

import (
	"encoding/json"
	"fmt"
	"math/big"
	"math/rand"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestCanonNumber pins the canonical form of a number: the form that earlier
// releases stored where that is the number itself, so that an approval that
// waits keeps its key, and every digit where it is not.
func TestCanonNumber(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"a whole number", "42", "42"},
		{"minus zero", "-0", "0"},
		{"a fraction of zeros", "1.0", "1"},
		{"a trailing zero", "1.10", "1.1"},
		{"a short exponent", "1e3", "1000"},
		{"an upper case exponent with a sign", "1.5E-7", "1.5e-07"},
		{"minus zero with a point", "-0.0", "0"},
		{"zero with an exponent past every number", "0e-99999999999999999999", "0"},
		{"past 2^53, written short", "1e18", "1e+18"},
		{"the last whole number a float holds", "9007199254740992.0", "9007199254740992"},
		{"a whole number past 64 bits", "123456789012345678901234567890", "123456789012345678901234567890"},
		{"past every float", "1e400", "1e400"},
		{"an exponent of 999999999", "1e999999999", "1e999999999"},

		{"the number of the live run", "1.234567890123456789e18", "1234567890123456789"},
		{"its neighbour as a float", "1.234567890123456800e18", "1.2345678901234568e+18"},
		{"more digits than a float of 0.1", "0.1000000000000000055", "1000000000000000055e-19"},
		{"zeros at both ends of more digits", "-0.10000000000000000550", "-1000000000000000055e-19"},
		{"the neighbour of 2^53", "9007199254740993.0", "9007199254740993"},
		{"a whole number past 64 bits with a point", "12345678901234567890.0", "1234567890123456789e1"},
		{"the smallest whole number of 64 bits", "-9223372036854775808.0", "-9223372036854775808"},
		{"one below it", "-9223372036854775809.0", "-9223372036854775809e0"},
		{"too small for a float", "1e-400", "1e-400"},
		{"an exponent of -999999999", "1e-999999999", "1e-999999999"},
		{"an exponent past 64 bits", "1e-99999999999999999999", "1e-99999999999999999999"},
	} {
		if got := canonNumber(json.Number(tc.in)); got != tc.want {
			t.Errorf("%s: %s reads as %s, want %s", tc.name, tc.in, got, tc.want)
		}
		if again := canonNumber(json.Number(tc.want)); again != tc.want {
			t.Errorf("%s: %s reads as %s the second time", tc.name, tc.want, again)
		}
	}
}

// TestCanonNumberTellsNumbersApart pins which spellings bind an approval for
// each other: the ones of one number, and never two numbers, however close.
func TestCanonNumberTellsNumbersApart(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		same bool
	}{
		{"1.10", "1.1", true},
		{"5.0", "5", true},
		{"1000", "1e3", true},
		{"1.234567890123456789e18", "1234567890123456789", true},
		{"1.234567890123456789e18", "1234567890.123456789E+9", true},
		{"0.10000000000000000550", "1.00000000000000005500e-1", true},
		{"9007199254740993.0", "9007199254740993", true},
		{"1.234567890123456789e18", "1.234567890123456800e18", false},
		{"0.1", "0.1000000000000000055", false},
		{"9007199254740993.0", "9007199254740992", false},
		{"9007199254740993.0", "9007199254740994", false},
		{"1e-400", "0", false},
		{"1e-400", "1e-401", false},
		{"1e-999999999", "1e-999999998", false},
		{"1e-99999999999999999999", "1e-99999999999999999998", false},
		{"1e400", "1e401", false},
		{"0.30000000000000004", "0.3", false},
		{"-0.1000000000000000055", "0.1000000000000000055", false},
	} {
		a, b := canonNumber(json.Number(tc.a)), canonNumber(json.Number(tc.b))
		if (a == b) != tc.same {
			t.Errorf("%s reads as %s and %s as %s, want the same = %v", tc.a, a, tc.b, b, tc.same)
		}
	}
}

// storedForm is the canonical form of a number in the releases up to 2.5,
// which approvals that wait were stored under.
func storedForm(s string) string {
	if i, err := strconv.ParseInt(s, 10, 64); err == nil {
		return strconv.FormatInt(i, 10)
	}
	if !strings.ContainsAny(s, ".eE") {
		return s
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return s
	}
	if f == float64(int64(f)) && f >= -1<<53 && f <= 1<<53 {
		return strconv.FormatInt(int64(f), 10)
	}
	return strconv.FormatFloat(f, 'g', -1, 64)
}

// TestCanonNumberIsTheNumber holds the canonical form of many numbers against
// exact arithmetic: read as a number it is the one that was written, a second
// pass changes nothing, and it is the stored form wherever that is exact.
func TestCanonNumberIsTheNumber(t *testing.T) {
	seed := time.Now().UnixNano()
	r := rand.New(rand.NewSource(seed)) // #nosec G404 -- test input, not crypto
	exact := func(s string) *big.Rat {
		v, ok := new(big.Rat).SetString(s)
		if !ok {
			t.Fatalf("%q is no number", s)
		}
		return v
	}
	for range 20000 {
		in := strconv.FormatInt(r.Int63n(1<<(1+r.Intn(62))), 10)
		if r.Intn(2) == 0 {
			in = "-" + in
		}
		if r.Intn(3) > 0 {
			in += "." + fmt.Sprintf("%0*d", 1+r.Intn(20), r.Int63n(1<<(1+r.Intn(62))))
		}
		if r.Intn(2) == 0 {
			in += fmt.Sprintf("%c%+d", "eE"[r.Intn(2)], r.Intn(60)-30)
		}
		got := canonNumber(json.Number(in))
		if exact(got).Cmp(exact(in)) != 0 {
			t.Fatalf("%s reads as %s, which is another number (seed %d)", in, got, seed)
		}
		if again := canonNumber(json.Number(got)); again != got {
			t.Fatalf("%s reads as %s and then as %s (seed %d)", in, got, again, seed)
		}
		if old := storedForm(in); exact(old).Cmp(exact(in)) == 0 && old != got {
			t.Fatalf("%s reads as %s, and approvals that wait hold %s (seed %d)", in, got, old, seed)
		}
	}
}
