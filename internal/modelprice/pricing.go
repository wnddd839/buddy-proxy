package modelprice

import (
	"math"
	"strconv"
	"strings"
)

// ParseCredits strictly parses a credit multiplier string from the domestic
// and international catalogs. Accepted forms are a bare number (for example
// "0", "0.00", "1") and the international "x" prefixed form, optionally
// followed by a separate "credit" / "credits" token (case-insensitive,
// arbitrary surrounding whitespace such as "x0.00 credits" or " X0.29 CREDITS ").
//
// Empty strings, "<nil>", negative numbers, NaN/Inf, malformed tokens, and any
// trailing extra token are rejected. The returned value is only meaningful
// when ok is true.
func ParseCredits(raw string) (float64, bool) {
	text := strings.TrimSpace(raw)
	if text == "" || strings.EqualFold(text, "<nil>") {
		return 0, false
	}
	if strings.HasPrefix(text, "x") || strings.HasPrefix(text, "X") {
		text = strings.TrimSpace(text[1:])
	}
	fields := strings.Fields(text)
	if len(fields) == 0 || len(fields) > 2 {
		return 0, false
	}
	if len(fields) == 2 && !strings.EqualFold(fields[1], "credit") && !strings.EqualFold(fields[1], "credits") {
		return 0, false
	}
	number := fields[0]
	if number == "" || strings.HasPrefix(number, "-") || strings.HasPrefix(number, "+") {
		return 0, false
	}
	// ParseFloat accepts hex floats, underscores and scientific notation (e.g.
	// 1e-400 would silently underflow to 0 and look free); credits are plain decimals.
	if strings.ContainsAny(number, "xXpPeE_") {
		return 0, false
	}
	value, err := strconv.ParseFloat(number, 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
		return 0, false
	}
	return value, true
}

// Classify decides whether a model is free using only its credits value.
// A model is free if and only if credits parse successfully and equal zero.
// ok is false when credits are missing or unparseable (unknown/free omitted).
// Model IDs (including -free/-paid suffixes) and tags must never be consulted.
func Classify(raw string) (multiplier float64, free bool, ok bool) {
	multiplier, ok = ParseCredits(raw)
	if !ok {
		return 0, false, false
	}
	return multiplier, multiplier == 0, true
}
