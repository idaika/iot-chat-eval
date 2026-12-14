package chat

import (
	"strconv"
	"strings"
)

// Languages of the chat.
const (
	Spanish = "es"
	English = "en"
)

// decimals is the number of decimals shown for a unit.
func decimals(unit string) int {
	switch unit {
	case "%", "dBm", "W/m²", "s":
		return 0
	}
	return 1
}

// formatNumber writes v with d decimals: a decimal comma in Spanish, a
// point in English; no thousands separator.
func formatNumber(lang string, v float64, d int) string {
	s := strconv.FormatFloat(v, 'f', d, 64)
	if s == "-0" || strings.HasPrefix(s, "-0.") && strings.Trim(s[3:], "0") == "" {
		s = strings.TrimPrefix(s, "-")
	}
	if lang == Spanish {
		s = strings.Replace(s, ".", ",", 1)
	}
	return s
}

// formatValue writes a value with its unit, the way each language writes it.
func formatValue(lang string, v float64, unit string) string {
	n := formatNumber(lang, v, decimals(unit))
	switch {
	case unit == "":
		return n
	case unit == "%" && lang == English:
		return n + "%"
	default:
		return n + " " + unit
	}
}

// FormatValue and Decimals write values as the answers do, for the
// reference set's scoring (refset).
func FormatValue(lang string, v float64, unit string) string { return formatValue(lang, v, unit) }

// Decimals is the number of decimals shown for a unit.
func Decimals(unit string) int { return decimals(unit) }
