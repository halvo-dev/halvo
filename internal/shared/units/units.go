// Package units formats byte sizes for mails and the CLI (SPEC-0013 D17,
// D25(18); SPEC-0014 D40). It is the Go counterpart of
// web/app/src/lib/format.ts and, with it, the only producer of unit strings:
// the instance setting app.units selects binary IEC units (KiB, MiB, …; the
// default) or decimal SI units (kB, MB, …) for the whole instance, and a
// user's AccountPreferences.units overrides it (null follows the instance).
// Limits stay stored in MiB; FormatMiB renders them.
//
// The output follows formatBytes of format.ts: whole bytes below one unit
// step, else at most one fraction digit, with the locale's decimal and
// grouping separators ("1.5 MiB", "1,5 MiB"). Two differences, which
// TASK-0137 aligns in format.ts: a value that rounds up to the next step
// moves to the next unit (1023.95 KiB is "1 MiB", not "1,024 KiB"), and
// the units go up to EiB/EB (format.ts stops at PiB).
package units

import (
	"math"
	"strconv"
	"strings"
)

// System is the unit system of app.units and AccountPreferences.units.
type System string

const (
	// Binary is IEC units with base 1024 (KiB, MiB, GiB, …), the default.
	Binary System = "binary"
	// Decimal is SI units with base 1000 (kB, MB, GB, …).
	Decimal System = "decimal"
)

// MiB is one mebibyte in bytes, the storage unit of limits.
const MiB = 1 << 20

var (
	binaryLabels  = [...]string{"B", "KiB", "MiB", "GiB", "TiB", "PiB", "EiB"}
	decimalLabels = [...]string{"B", "kB", "MB", "GB", "TB", "PB", "EB"}
)

// Parse reads a stored setting value; ok is false for anything but
// "binary" or "decimal" (an empty value included).
func Parse(s string) (System, bool) {
	switch System(s) {
	case Binary, Decimal:
		return System(s), true
	}
	return "", false
}

// Resolve applies the precedence of SPEC-0014 D40: the user's override,
// then the instance's app.units, then Binary. Invalid values are skipped.
func Resolve(user, instance string) System {
	if s, ok := Parse(user); ok {
		return s
	}
	if s, ok := Parse(instance); ok {
		return s
	}
	return Binary
}

func (s System) step() (float64, []string) {
	if s == Decimal {
		return 1000, decimalLabels[:]
	}
	return 1024, binaryLabels[:]
}

// FormatBytes renders n bytes in the system s and the locale ("de" uses a
// decimal comma and a period for grouping; every other locale is English).
// A negative n is rendered as the plain number of bytes.
func FormatBytes(n int64, s System, locale string) string {
	if n < 0 {
		return group(strconv.FormatInt(n, 10), locale) + " B"
	}
	step, labels := s.step()
	value := float64(n)
	unit := 0
	for value >= step && unit < len(labels)-1 {
		value /= step
		unit++
	}
	if unit > 0 {
		// One fraction digit, rounded half away from zero like
		// Intl.NumberFormat; a value that rounds up to the step moves to
		// the next unit ("1024.0 KiB" is "1 MiB").
		value = math.Round(value*10) / 10
		if value >= step && unit < len(labels)-1 {
			value /= step
			unit++
		}
	}
	return number(value, unit > 0, locale) + " " + labels[unit]
}

// Bound renders a fixed protocol or parser bound of n bytes for operator
// text (API detail fields, errors, logs and CLI output stay English,
// SPEC-0013 D15) in binary units, exactly as the code enforces it; the
// SPA shows its own catalog text in app.units for the same error code.
func Bound(n int64) string { return FormatBytes(n, Binary, "en") }

// FormatMiB renders a limit stored in MiB (SPEC-0014 D40). A value whose
// byte count overflows int64 is rendered in the largest unit.
func FormatMiB(mib int64, s System, locale string) string {
	if mib > math.MaxInt64/MiB {
		mib = math.MaxInt64 / MiB
	}
	return FormatBytes(mib*MiB, s, locale)
}

// number formats v with at most one fraction digit when fraction is set
// (a trailing ".0" is dropped, as maximumFractionDigits: 1 does).
func number(v float64, fraction bool, locale string) string {
	if !fraction {
		return group(strconv.FormatFloat(v, 'f', 0, 64), locale)
	}
	s := strconv.FormatFloat(v, 'f', 1, 64)
	whole, frac, _ := strings.Cut(s, ".")
	out := group(whole, locale)
	if frac != "" && frac != "0" {
		out += decimalSeparator(locale) + frac
	}
	return out
}

func german(locale string) bool {
	l := strings.ToLower(locale)
	return l == "de" || strings.HasPrefix(l, "de-") || strings.HasPrefix(l, "de_")
}

func decimalSeparator(locale string) string {
	if german(locale) {
		return ","
	}
	return "."
}

// group inserts the locale's thousands separator into a run of digits
// (with an optional leading minus sign).
func group(digits, locale string) string {
	sep := ","
	if german(locale) {
		sep = "."
	}
	sign := ""
	if strings.HasPrefix(digits, "-") {
		sign, digits = "-", digits[1:]
	}
	if len(digits) <= 3 {
		return sign + digits
	}
	var b strings.Builder
	head := len(digits) % 3
	if head > 0 {
		b.WriteString(digits[:head])
	}
	for i := head; i < len(digits); i += 3 {
		if b.Len() > 0 {
			b.WriteString(sep)
		}
		b.WriteString(digits[i : i+3])
	}
	return sign + b.String()
}
