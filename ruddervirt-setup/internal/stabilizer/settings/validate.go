// SPDX-License-Identifier: GPL-3.0-only

package settings

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/api/resource"
)

// maxQuantityLen is an exact copy of maxQuantityLen in
// internal/handler/upgrade.go of stabilizer. A resource quantity is never
// close to this length ("1500Gi" has 6 characters). The check rejects a
// payload that is too large before resource.ParseQuantity gets it.
const maxQuantityLen = 32

// ParseStabilizerSettingValue is the only validator on this path. A settings
// change from the cloud UI goes through the Go handler of stabilizer
// (validateSetting in internal/handler/upgrade.go) before it gets to the
// cluster. A value that this tool writes goes directly into spec.values, and
// nothing else checks it. Nothing later rejects a bad value. It goes to a
// cluster that nobody can reach remotely to fix it. Thus this function
// enforces exactly the same rules as the handler of stabilizer. It uses the
// real Kubernetes quantity parser (resource.ParseQuantity), not an
// approximation, so the results are identical.
//
// raw is the literal --set value of the operator. The literal string
// "unlimited" (in uppercase or lowercase) is an alias for d.Unlimited, when
// d has one. Thus nobody needs to know that 0 or "" means "no limit".
func ParseStabilizerSettingValue(d StabilizerSettingDef, raw string) (any, error) {
	if strings.EqualFold(strings.TrimSpace(raw), "unlimited") {
		if !d.HasUnlimited() {
			return nil, fmt.Errorf("%s has no \"unlimited\" value", d.Key)
		}
		raw = fmt.Sprint(d.Unlimited)
	}

	switch d.Type {
	case StabilizerSettingBool:
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "true":
			return true, nil
		case "false":
			return false, nil
		default:
			return nil, fmt.Errorf("%s must be a boolean (true or false), got %q", d.Key, raw)
		}

	case StabilizerSettingInt:
		n, err := strconv.Atoi(strings.TrimSpace(raw))
		if err != nil {
			return nil, fmt.Errorf("%s must be an integer, got %q", d.Key, raw)
		}
		if float64(n) < d.Min || float64(n) > d.Max {
			return nil, fmt.Errorf("%s must be between %g and %g, got %d", d.Key, d.Min, d.Max, n)
		}
		return n, nil

	case StabilizerSettingQuantity:
		q := strings.TrimSpace(raw)
		if q == "" {
			if !d.HasUnlimited() {
				return nil, fmt.Errorf("%s must not be empty", d.Key)
			}
			return "", nil // the documented "unlimited" for quantity settings
		}
		if len(q) > maxQuantityLen {
			return nil, fmt.Errorf("%s is %d characters; a resource quantity is never that long", d.Key, len(q))
		}
		if _, err := resource.ParseQuantity(q); err != nil {
			return nil, fmt.Errorf("%s must be a Kubernetes quantity such as \"16Gi\" (or \"unlimited\"), got %q", d.Key, q)
		}
		return q, nil

	case StabilizerSettingRatio:
		// The same rules as the TypeRatio case of validateSetting in
		// stabilizer.
		f, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
		if err != nil {
			return nil, fmt.Errorf("%s must be a number, got %q", d.Key, raw)
		}
		// ParseFloat accepts "NaN" and "Inf", and NaN fails every
		// comparison below.
		if math.IsNaN(f) || math.IsInf(f, 0) || f < d.Min || f > d.Max {
			return nil, fmt.Errorf("%s must be between %g and %g, got %g", d.Key, d.Min, d.Max, f)
		}
		if !hasAtMostDecimals(f, StabilizerSettingRatioDecimals) {
			return nil, fmt.Errorf("%s may have at most %d digits after the decimal point, got %g", d.Key, StabilizerSettingRatioDecimals, f)
		}
		return f, nil

	default:
		return nil, fmt.Errorf("%s has unknown type %q", d.Key, d.Type)
	}
}

// CoerceJSONValue changes a value decoded from `kubectl -o json` into the Go
// type that ParseStabilizerSettingValue returns for d. The decoded value
// comes from a general map[string]any tree, where JSON numbers are float64.
// After the change, declared, applied, and requested values compare
// directly. ok is false if raw is not a valid encoding of the type of d, for
// example a float64 that is not a whole number for an int setting. Callers
// must treat that as "the resource does not agree with the manifest" and
// must not change the value silently.
func CoerceJSONValue(d StabilizerSettingDef, raw any) (any, bool) {
	switch d.Type {
	case StabilizerSettingBool:
		b, ok := raw.(bool)
		return b, ok
	case StabilizerSettingInt:
		switch n := raw.(type) {
		case float64:
			if math.Trunc(n) != n {
				return nil, false
			}
			return int(n), true
		case int:
			return n, true
		default:
			return nil, false
		}
	case StabilizerSettingQuantity:
		s, ok := raw.(string)
		return s, ok
	case StabilizerSettingRatio:
		// A whole-number ratio is still a float64, so that 6 from the
		// resource compares equal to a request for 6.
		switch n := raw.(type) {
		case float64:
			return n, true
		case int:
			return float64(n), true
		default:
			return nil, false
		}
	default:
		return nil, false
	}
}

// hasAtMostDecimals reports whether f, written in its shortest decimal form,
// has at most n digits after the decimal point. It is an exact copy of
// hasAtMostDecimals in internal/handler/upgrade.go of stabilizer. It counts
// on the text, not on f*10^n, because 1.1*100 is 110.00000000000001 in
// binary.
func hasAtMostDecimals(f float64, n int) bool {
	s := strconv.FormatFloat(f, 'f', -1, 64)
	dot := strings.IndexByte(s, '.')
	return dot < 0 || len(s)-dot-1 <= n
}

// StabilizerSettingValuesEqual reports whether a and b are the same setting
// value. Both must already have the Go type of d (see
// ParseStabilizerSettingValue and CoerceJSONValue). Quantities compare by
// value with resource.ParseQuantity (for example "1Gi" == "1024Mi"), not
// byte by byte. A merge patch that changes only the spelling of a quantity
// still restarts the release for no reason. This function exists to find
// exactly that write with no effect. An empty quantity string ("unlimited")
// is equal only to another empty string.
func StabilizerSettingValuesEqual(d StabilizerSettingDef, a, b any) bool {
	switch d.Type {
	case StabilizerSettingQuantity:
		as, aok := a.(string)
		bs, bok := b.(string)
		if !aok || !bok {
			return false
		}
		if as == "" || bs == "" {
			return as == bs
		}
		aq, aerr := resource.ParseQuantity(as)
		bq, berr := resource.ParseQuantity(bs)
		if aerr != nil || berr != nil {
			return as == bs
		}
		return aq.Cmp(bq) == 0
	default:
		return a == b
	}
}

// FormatStabilizerSettingValue renders value (in the Go type of d) for
// display. If value is the declared unlimited value of d, it adds
// "(unlimited)". Thus an operator sees what a plain 0 or empty string means
// and does not need to know the convention.
func FormatStabilizerSettingValue(d StabilizerSettingDef, value any) string {
	var s string
	switch v := value.(type) {
	case bool:
		s = strconv.FormatBool(v)
	case int:
		s = strconv.Itoa(v)
	case float64:
		s = strconv.FormatFloat(v, 'f', -1, 64)
	case string:
		if v == "" {
			s = `""`
		} else {
			s = v
		}
	default:
		s = fmt.Sprint(v)
	}
	if d.HasUnlimited() && StabilizerSettingValuesEqual(d, value, mustCoerceUnlimited(d)) {
		s += " (unlimited)"
	}
	return s
}

// mustCoerceUnlimited returns d.Unlimited in the Go type that
// ParseStabilizerSettingValue makes. Call it only when d.HasUnlimited() is
// true.
func mustCoerceUnlimited(d StabilizerSettingDef) any {
	switch d.Type {
	case StabilizerSettingInt:
		switch n := d.Unlimited.(type) {
		case int:
			return n
		case float64:
			return int(n)
		}
	case StabilizerSettingQuantity:
		if s, ok := d.Unlimited.(string); ok {
			return s
		}
	}
	return d.Unlimited
}
