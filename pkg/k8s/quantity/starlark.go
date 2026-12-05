package quantity

import (
	"fmt"
	"math/big"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"
	"go.starlark.net/types"

	"piri.dev/piri/pkg/startype"
)

// Value is a quantity as a Starlark value (the result of quantity.parse).
// It supports + and - with other quantities, * and / by numbers,
// comparisons, and str() in canonical form. Assigned to a Quantity field of
// a typed object, it is stored as its canonical string.
type Value struct{ Q Quantity }

var (
	_ starlark.HasBinary  = Value{}
	_ starlark.HasUnary   = Value{}
	_ starlark.Comparable = Value{}
	_ starlark.HasAttrs   = Value{}
	_ starlark.TypedValue = Value{}
)

func (v Value) String() string        { return v.Q.String() }
func (v Value) Type() string          { return "quantity" }
func (v Value) Freeze()               {}
func (v Value) Truth() starlark.Bool  { return v.Q.Value.Sign() != 0 }
func (v Value) Hash() (uint32, error) { return starlark.String(v.Q.Value.RatString()).Hash() }

func (v Value) CompareSameType(op syntax.Token, y starlark.Value, depth int) (bool, error) {
	c := v.Q.Cmp(y.(Value).Q)
	switch op {
	case syntax.EQL:
		return c == 0, nil
	case syntax.NEQ:
		return c != 0, nil
	case syntax.LT:
		return c < 0, nil
	case syntax.LE:
		return c <= 0, nil
	case syntax.GT:
		return c > 0, nil
	case syntax.GE:
		return c >= 0, nil
	}
	return false, fmt.Errorf("quantity %s quantity not supported", op)
}

func (v Value) Unary(op syntax.Token) (starlark.Value, error) {
	switch op {
	case syntax.MINUS:
		return Value{Quantity{Value: new(big.Rat).Neg(v.Q.Value), Format: v.Q.Format}}, nil
	case syntax.PLUS:
		return v, nil
	}
	return nil, nil
}

func (v Value) Binary(op syntax.Token, y starlark.Value, side starlark.Side) (starlark.Value, error) {
	if o, ok := y.(Value); ok {
		r := new(big.Rat)
		switch op {
		case syntax.PLUS:
			r.Add(v.Q.Value, o.Q.Value)
		case syntax.MINUS:
			if side == starlark.Left {
				r.Sub(v.Q.Value, o.Q.Value)
			} else {
				r.Sub(o.Q.Value, v.Q.Value)
			}
		default:
			return nil, nil
		}
		f := v.Q.Format
		if side == starlark.Right {
			f = o.Q.Format
		}
		return Value{Quantity{Value: r, Format: f}}, nil
	}
	n, ok := ratOf(y)
	if !ok {
		return nil, nil
	}
	r := new(big.Rat)
	switch {
	case op == syntax.STAR:
		r.Mul(v.Q.Value, n)
	case op == syntax.SLASH && side == starlark.Left:
		if n.Sign() == 0 {
			return nil, fmt.Errorf("quantity division by zero")
		}
		r.Quo(v.Q.Value, n)
	default:
		return nil, nil
	}
	return Value{Quantity{Value: r, Format: v.Q.Format}}, nil
}

func (v Value) AttrNames() []string { return []string{"format", "milli_value", "value"} }

func (v Value) Attr(name string) (starlark.Value, error) {
	switch name {
	case "value":
		return starlark.MakeBigInt(v.Q.IntValue()), nil
	case "milli_value":
		return starlark.MakeBigInt(v.Q.MilliValue()), nil
	case "format":
		return starlark.String(v.Q.Format.String()), nil
	}
	return nil, nil
}

func ratOf(x starlark.Value) (*big.Rat, bool) {
	switch n := x.(type) {
	case starlark.Int:
		return new(big.Rat).SetInt(n.BigInt()), true
	case starlark.Float:
		r := new(big.Rat)
		if r.SetFloat64(float64(n)) == nil {
			return nil, false
		}
		return r, true
	}
	return nil, false
}

// FromStarlark parses a string, number or quantity value.
func FromStarlark(x starlark.Value) (Quantity, error) {
	switch v := x.(type) {
	case Value:
		return v.Q, nil
	case starlark.String:
		return Parse(string(v))
	}
	if r, ok := ratOf(x); ok {
		return FromNumber(r), nil
	}
	return Quantity{}, fmt.Errorf("want quantity string or number, got %s", x.Type())
}

// moduleMembers are the members of the quantity module.
var moduleMembers = starlark.StringDict{
	"parse": startype.Builtin(startype.NewFunction("quantity.parse", "(x: str | int | float | Quantity, /) -> Quantity", startype.Env(Type),
		"Parses a Kubernetes quantity (`\"500m\"`, `\"1Gi\"`) or a number. The result supports arithmetic and comparison."), func(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		var x starlark.Value
		if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &x); err != nil {
			return nil, err
		}
		q, err := FromStarlark(x)
		if err != nil {
			return nil, err
		}
		return Value{q}, nil
	}),
}

// ModuleType is the record type of the quantity module.
var ModuleType = startype.ModuleType("QuantityModule", "Kubernetes resource quantities: quantity.parse.", moduleMembers)

// Module is the `quantity` universe module (docs/04 "Built-in modules").
var Module = startype.NewModule(ModuleType, "quantity", moduleMembers)

// Type is the static type of quantity values, Quantity: q + q and q - q
// are quantities, q * n and q / n (n an int or float) too, and quantities
// are ordered among themselves.
var Type types.Type = quantityType{}

type quantityType struct{ types.Base }

var (
	_ types.HasFields     = quantityType{}
	_ types.HasBinary     = quantityType{}
	_ types.HasComparable = quantityType{}
	_ types.HasFieldNames = quantityType{}
)

func (quantityType) String() string { return "Quantity" }
func (quantityType) Doc() string {
	return "A Kubernetes resource quantity (quantity.parse): q + q, q - q, q * n, q / n, comparisons. Assigned to a field, it is stored in canonical form."
}

var quantityFields = map[string]struct {
	t   types.Type
	doc string
}{
	"value":       {types.Int, "The value rounded up to an integer."},
	"milli_value": {types.Int, "The value in thousandths, rounded up."},
	"format":      {types.Str, `The suffix format: "DecimalSI", "BinarySI" or "DecimalExponent".`},
}

func (quantityType) Field(name string, _ types.Context) types.Type { return quantityFields[name].t }
func (quantityType) FieldDoc(name string) string                   { return quantityFields[name].doc }
func (quantityType) FieldNames() []string                          { return []string{"format", "milli_value", "value"} }

func (quantityType) Binary(op syntax.Token, that types.Type, thisLeft bool) types.Type {
	if that == Type {
		if op == syntax.PLUS || op == syntax.MINUS {
			return Type
		}
		return nil
	}
	if that == types.Int || that == types.Float {
		if op == syntax.STAR || op == syntax.SLASH && thisLeft {
			return Type
		}
	}
	return nil
}

func (quantityType) ComparableWith(that types.Type, _ types.Context) bool { return that == Type }

// StarlarkType reports Quantity.
func (v Value) StarlarkType() types.Type { return Type }
