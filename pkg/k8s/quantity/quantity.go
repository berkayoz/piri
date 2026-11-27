// Package quantity parses and formats Kubernetes resource quantities
// ("100m", "1.5Gi", "2e3") with the same grammar and canonical form as
// k8s.io/apimachinery/pkg/api/resource, using exact rational arithmetic.
package quantity

import (
	"fmt"
	"math/big"
	"strings"
)

// Format is the suffix family a quantity is written in.
type Format int

const (
	DecimalSI       Format = iota // m, k, M, ... (and no suffix)
	BinarySI                      // Ki, Mi, Gi, ...
	DecimalExponent               // e3, E-6
)

func (f Format) String() string {
	return [...]string{"DecimalSI", "BinarySI", "DecimalExponent"}[f]
}

// Quantity is an exact quantity value plus the format it is printed in.
type Quantity struct {
	Value  *big.Rat
	Format Format
}

var (
	binarySuffixes = map[string]int{"Ki": 10, "Mi": 20, "Gi": 30, "Ti": 40, "Pi": 50, "Ei": 60}
	decimalSuffix  = map[string]int{"n": -9, "u": -6, "m": -3, "": 0, "k": 3, "M": 6, "G": 9, "T": 12, "P": 15, "E": 18}
)

// Parse parses a quantity string:
//
//	<quantity>     ::= <sign>? <number> <suffix>
//	<number>       ::= <digits> | <digits> "." <digits>? | "." <digits>
//	<suffix>       ::= <binarySI> | <decimalSI> | ("e" | "E") <sign>? <digits>
//	<binarySI>     ::= Ki | Mi | Gi | Ti | Pi | Ei
//	<decimalSI>    ::= n | u | m | "" | k | M | G | T | P | E
func Parse(s string) (Quantity, error) {
	bad := func() (Quantity, error) {
		return Quantity{}, fmt.Errorf("invalid quantity %q (examples: \"100m\", \"1.5\", \"128Mi\", \"1e3\")", s)
	}
	if s == "" {
		return bad()
	}
	i := 0
	neg := false
	if s[0] == '+' || s[0] == '-' {
		neg = s[0] == '-'
		i++
	}
	start := i
	for i < len(s) && isDigit(s[i]) {
		i++
	}
	intPart := s[start:i]
	frac := ""
	if i < len(s) && s[i] == '.' {
		i++
		fs := i
		for i < len(s) && isDigit(s[i]) {
			i++
		}
		frac = s[fs:i]
	}
	if intPart == "" && frac == "" {
		return bad()
	}
	num, ok := new(big.Int).SetString(intPart+frac+"0", 10) // "0" guards empty
	if !ok {
		return bad()
	}
	// num carries one extra trailing zero; scale by 10^-(len(frac)+1).
	val := new(big.Rat).SetFrac(num, pow10(len(frac)+1))
	suffix := s[i:]
	q := Quantity{Format: DecimalSI}
	switch {
	case suffix == "":
	case decimalSuffix[suffix] != 0:
		val.Mul(val, pow10Rat(decimalSuffix[suffix]))
	case binarySuffixes[suffix] > 0:
		q.Format = BinarySI
		val.Mul(val, new(big.Rat).SetInt(new(big.Int).Lsh(big.NewInt(1), uint(binarySuffixes[suffix]))))
	case suffix[0] == 'e' || suffix[0] == 'E':
		exp := suffix[1:]
		if exp != "" && (exp[0] == '+' || exp[0] == '-') {
			exp = exp[1:]
		}
		if exp == "" || strings.TrimFunc(exp, func(r rune) bool { return r >= '0' && r <= '9' }) != "" || len(exp) > 4 {
			return bad()
		}
		var e int
		fmt.Sscanf(suffix[1:], "%d", &e)
		q.Format = DecimalExponent
		val.Mul(val, pow10Rat(e))
	default:
		e, ok := decimalSuffix[suffix]
		if !ok {
			return bad()
		}
		val.Mul(val, pow10Rat(e))
	}
	if neg {
		val.Neg(val)
	}
	q.Value = val
	return q, nil
}

// FromNumber returns the quantity for a plain number.
func FromNumber(r *big.Rat) Quantity { return Quantity{Value: new(big.Rat).Set(r), Format: DecimalSI} }

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func pow10(n int) *big.Int { return new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(n)), nil) }

func pow10Rat(e int) *big.Rat {
	if e >= 0 {
		return new(big.Rat).SetInt(pow10(e))
	}
	return new(big.Rat).SetFrac(big.NewInt(1), pow10(-e))
}

// String returns the canonical form, as Kubernetes prints it: the largest
// suffix that keeps the mantissa an integer. Values finer than 1n are
// rounded up to 1n, as Kubernetes does.
func (q Quantity) String() string {
	v := q.Value
	if v == nil {
		return "0"
	}
	if q.Format == BinarySI && v.IsInt() {
		n := new(big.Int).Abs(v.Num())
		if n.Cmp(big.NewInt(1024)) >= 0 {
			shift := 0
			for shift+10 <= 60 && n.TrailingZeroBits() >= uint(shift+10) {
				shift += 10
			}
			m := new(big.Int).Rsh(n, uint(shift))
			if v.Sign() < 0 {
				m.Neg(m)
			}
			for name, bits := range binarySuffixes {
				if bits == shift {
					return m.String() + name
				}
			}
			return m.String()
		}
	}
	// Decimal: mantissa * 10^exp with exp a multiple of 3, as large as possible.
	nano := new(big.Rat).Mul(v, pow10Rat(9))
	m := new(big.Int).Quo(nano.Num(), nano.Denom())
	if new(big.Rat).SetInt(m).Cmp(nano) != 0 {
		// Round away from zero to the next nano (Kubernetes rounds up).
		if v.Sign() >= 0 {
			m.Add(m, big.NewInt(1))
		} else {
			m.Sub(m, big.NewInt(1))
		}
	}
	exp := -9
	if m.Sign() == 0 {
		return "0"
	}
	thousand := big.NewInt(1000)
	for exp < 18 {
		qt, r := new(big.Int).QuoRem(m, thousand, new(big.Int))
		if r.Sign() != 0 {
			break
		}
		m, exp = qt, exp+3
	}
	if q.Format == DecimalExponent {
		if exp == 0 {
			return m.String()
		}
		return fmt.Sprintf("%se%d", m, exp)
	}
	for name, e := range decimalSuffix {
		if e == exp {
			return m.String() + name
		}
	}
	return m.String()
}

// Cmp compares two quantities by value.
func (q Quantity) Cmp(o Quantity) int { return q.Value.Cmp(o.Value) }

// Float returns the value as a float64.
func (q Quantity) Float() float64 { f, _ := q.Value.Float64(); return f }

// MilliValue returns the value in thousandths, rounded up (Kubernetes' MilliValue).
func (q Quantity) MilliValue() *big.Int { return ceil(new(big.Rat).Mul(q.Value, pow10Rat(3))) }

// IntValue returns the value rounded up to an integer (Kubernetes' Value).
func (q Quantity) IntValue() *big.Int { return ceil(q.Value) }

func ceil(r *big.Rat) *big.Int {
	qt, rem := new(big.Int).QuoRem(r.Num(), r.Denom(), new(big.Int))
	if rem.Sign() > 0 {
		qt.Add(qt, big.NewInt(1))
	}
	return qt
}
