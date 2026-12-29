package accounts

import "strings"

// IsPIIIdentifier reports whether value looks like an email address or a
// phone number (including legacy JWT-derived identifiers). These values must
// never be surfaced raw in summaries or reused as display names.
func IsPIIIdentifier(value string) bool {
	v := strings.TrimSpace(value)
	if v == "" {
		return false
	}
	if isEmailLike(v) {
		return true
	}
	return isPhoneLike(v)
}

func isEmailLike(v string) bool {
	if strings.ContainsAny(v, " \t\r\n") {
		return false
	}
	at := strings.LastIndex(v, "@")
	if at <= 0 || at >= len(v)-1 {
		return false
	}
	local, domain := v[:at], v[at+1:]
	if strings.Contains(local, "@") || !strings.Contains(domain, ".") {
		return false
	}
	return true
}

func isPhoneLike(v string) bool {
	digits := make([]byte, 0, len(v))
	for i := 0; i < len(v); i++ {
		ch := v[i]
		switch {
		case ch >= '0' && ch <= '9':
			digits = append(digits, ch)
		case ch == ' ' || ch == '-' || ch == '+' || ch == '(' || ch == ')':
			// allowed separators
		default:
			return false
		}
	}
	if len(digits) < 7 || len(digits) > 15 {
		return false
	}
	// Require a leading digit after separators; reject values with no digits.
	return true
}

// MaskPIIIdentifier masks email/phone-shaped values for display while
// leaving identifiers such as WorkBuddy UUIDs untouched.
func MaskPIIIdentifier(value string) string {
	v := strings.TrimSpace(value)
	if v == "" {
		return ""
	}
	if isEmailLike(v) {
		at := strings.LastIndex(v, "@")
		local := []rune(v[:at])
		if len(local) == 0 {
			return "***"
		}
		return string(local[:1]) + "***@" + v[at+1:]
	}
	if isPhoneLike(v) {
		digits := make([]byte, 0, len(v))
		for i := 0; i < len(v); i++ {
			if v[i] >= '0' && v[i] <= '9' {
				digits = append(digits, v[i])
			}
		}
		if len(digits) >= 7 {
			if len(digits) >= 11 {
				return string(digits[:3]) + "****" + string(digits[len(digits)-4:])
			}
			return string(digits[:2]) + "****" + string(digits[len(digits)-2:])
		}
		return "***"
	}
	return v
}

// SanitizeIdentityValue returns "" for email/phone-shaped values so callers
// never persist them into identity fields or default labels.
func SanitizeIdentityValue(value string) string {
	v := strings.TrimSpace(value)
	if v == "" || IsPIIIdentifier(v) {
		return ""
	}
	return v
}
