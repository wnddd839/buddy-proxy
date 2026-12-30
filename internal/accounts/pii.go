package accounts

import (
	"strings"
	"unicode"
)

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

// isPhoneLike accepts only CN mobile numbers (11 digits, 1[3-9]xxxxxxxxx)
// or international numbers with a leading + and 8-15 digits (spaces/hyphens
// allowed). Dates, QQ numbers and other plain numeric strings are not phones.
func isPhoneLike(v string) bool {
	v = strings.TrimSpace(v)
	if v == "" {
		return false
	}
	plus := strings.HasPrefix(v, "+")
	digits := make([]byte, 0, len(v))
	for i := 0; i < len(v); i++ {
		ch := v[i]
		switch {
		case ch >= '0' && ch <= '9':
			digits = append(digits, ch)
		case ch == ' ' || ch == '-':
			// allowed separators
		case ch == '+' && i == 0:
			// leading international prefix
		default:
			return false
		}
	}
	if plus {
		return len(digits) >= 8 && len(digits) <= 15
	}
	return isCNMobile(string(digits))
}

func isCNMobile(digits string) bool {
	if len(digits) != 11 || digits[0] != '1' {
		return false
	}
	return digits[1] >= '3' && digits[1] <= '9'
}

// MaskPIIIdentifier masks email/phone-shaped values for display while
// leaving identifiers such as WorkBuddy UUIDs and dates untouched.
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
		d := string(digits)
		if strings.HasPrefix(d, "86") && isCNMobile(d[2:]) {
			d = d[2:]
		}
		if len(d) >= 11 {
			return d[:3] + "****" + d[len(d)-4:]
		}
		if len(d) >= 7 {
			return d[:2] + "****" + d[len(d)-4:]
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

// SanitizeDisplayName normalizes a local/desktop display name. It rejects
// PII-shaped values and control characters and bounds the stored length.
func SanitizeDisplayName(value string) string {
	v := strings.TrimSpace(value)
	if v == "" || IsPIIIdentifier(v) {
		return ""
	}
	out := make([]rune, 0, len(v))
	for _, r := range v {
		if unicode.IsControl(r) {
			return ""
		}
		out = append(out, r)
		if len(out) >= 100 {
			break
		}
	}
	return strings.TrimSpace(string(out))
}

// AccountHeaderUserID returns the only value safe to send as upstream
// X-User-Id: Profile.UID wins; a non-PII legacy authStatus.UserID is the only
// fallback. Email/phone-shaped legacy ids, usernames and nicknames are never
// returned.
func AccountHeaderUserID(account Account) string {
	if account.Profile != nil {
		if uid := strings.TrimSpace(account.Profile.UID); uid != "" && !IsPIIIdentifier(uid) {
			return uid
		}
	}
	if legacy := strings.TrimSpace(account.AuthStatus.UserID); legacy != "" && !IsPIIIdentifier(legacy) {
		return legacy
	}
	return ""
}
