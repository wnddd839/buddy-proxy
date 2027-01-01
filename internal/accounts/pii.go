package accounts

import (
	"net"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/wnddd839/codebuddy-proxy/internal/profile"
)

// piiSpan is a half-open rune range in the normalized PII scan representation.
type piiSpan struct {
	start int
	end   int
	kind  byte // 'e' email, 'p' phone
}

// normalizeWidthRune folds full-width ASCII/digits, Unicode spaces and common
// dash/dot punctuation variants so embedded email/phone shapes cannot hide
// behind common obfuscation. This mirrors profile.normalizeWidthRune so the
// accounts scanner stays semantically aligned with the profile scanner.
func normalizeWidthRune(r rune) rune {
	if r >= 0xFF01 && r <= 0xFF5E {
		return r - 0xFEE0
	}
	if r == 0x3000 {
		return ' '
	}
	switch r {
	case 0x2010, 0x2011, 0x2012, 0x2013, 0x2014, 0x2015, 0x2212, 0xFE58, 0xFE63, 0x2E3A:
		return '-'
	case 0x00B7, 0x2022, 0x2027, 0x30FB, 0xFE7C:
		return '.'
	case 0x3002, 0xFF61: // Chinese/Japanese ideographic full stop
		return '.'
	}
	return r
}

// normalizeForPIIScanWithMap folds characters while keeping a map from each
// normalized rune back to its original rune index.
func normalizeForPIIScanWithMap(orig []rune) ([]rune, []int) {
	out := make([]rune, 0, len(orig))
	idx := make([]int, 0, len(orig))
	for i, r := range orig {
		r = normalizeWidthRune(r)
		switch {
		case r == 0 || unicode.Is(unicode.Cf, r):
			continue
		case unicode.IsSpace(r):
			r = ' '
		}
		out = append(out, r)
		idx = append(idx, i)
	}
	return out, idx
}

func isASCIIDigit(r rune) bool { return r >= '0' && r <= '9' }

func isASCIILetter(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
}

func isPhoneSeparatorRune(r rune) bool {
	switch r {
	case ' ', '\t', '-', '(', ')', '.', '/', '_', ':':
		return true
	}
	return false
}

func piiScanHints(value string) (hasAt, hasDigit, nonASCII bool) {
	for i := 0; i < len(value); {
		b := value[i]
		if b < utf8.RuneSelf {
			if b == '@' {
				hasAt = true
			} else if b >= '0' && b <= '9' {
				hasDigit = true
			}
			i++
			continue
		}
		nonASCII = true
		r, size := utf8.DecodeRuneInString(value[i:])
		if r == 0xFF20 {
			hasAt = true
		} else if r >= 0xFF10 && r <= 0xFF19 {
			hasDigit = true
		}
		i += size
	}
	return
}

// mayContainPII is a cheap precheck. It must never return false for a value
// the structural scanner would match. A phone-shaped match needs either '@'
// (email), '+' (international phone) or a '1' digit (CN mobile / prefixed CN
// mobile); plain display names, short labels and version tokens stay allocation
// free on this fast path.
func mayContainPII(value string) bool {
	if value == "" {
		return false
	}
	hasAt, hasDigit, nonASCII := piiScanHints(value)
	if !hasAt && !hasDigit {
		return false
	}
	if !nonASCII {
		if hasAt {
			return true
		}
		for i := 0; i < len(value); i++ {
			// Normalization folds ASCII controls (newline/tab/NUL etc.) to
			// separators or removes them, so the structural scanner must run.
			if value[i] < 0x20 {
				return true
			}
			if value[i] == '+' {
				return true
			}
			if value[i] != '1' {
				continue
			}
			for j := i + 1; j < len(value); j++ {
				c := value[j]
				if c >= '0' && c <= '9' {
					if c >= '3' && c <= '9' {
						return true
					}
					break
				}
				if isPhoneSeparatorByte(c) {
					continue
				}
				break
			}
		}
		return false
	}
	return true
}

func isPhoneSeparatorByte(c byte) bool {
	switch c {
	case ' ', '\t', '-', '(', ')', '.', '/', '_', ':':
		return true
	}
	return false
}

// isEmailLocalRune matches the profile scanner's RFC 5322 dot-atom local
// characters plus Unicode letters/numbers.
func isEmailLocalRune(r rune) bool {
	if r < utf8.RuneSelf {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			return true
		}
		switch r {
		case '.', '_', '%', '+', '-', '!', '#', '$', '&', '\'', '*', '/', '=', '?', '^', 0x60, '{', '|', '}', '~':
			return true
		}
		return false
	}
	return unicode.IsLetter(r) || unicode.IsNumber(r)
}

func isEmailDomainRune(r rune) bool {
	if r < utf8.RuneSelf {
		return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '-' || r == '_'
	}
	return unicode.IsLetter(r) || unicode.IsNumber(r) || r == '.' || r == '-'
}

func isDomainLiteralRune(r rune) bool {
	if r >= utf8.RuneSelf {
		return false
	}
	return isASCIILetter(r) || isASCIIDigit(r) || r == '.' || r == ':' || r == '-' || r == '_' || r == '%'
}

func isQuotedLocalRune(r rune) bool {
	return r != 0 && r != '"' && r != '\\' && !unicode.IsControl(r)
}

// emailLocalStart finds the local-part start for an '@' at index at. Double
// quoted local parts (including spaces) are supported; single quotes are local
// characters per RFC 5322 and are handled by the normal backward scan.
func emailLocalStart(norm []rune, at int) (int, bool) {
	if at <= 0 {
		return 0, false
	}
	if norm[at-1] == '"' {
		end := at - 1
		for k := end - 1; k >= 0; k-- {
			if norm[k] != '"' {
				continue
			}
			bs := 0
			for m := k - 1; m >= 0 && norm[m] == '\\'; m-- {
				bs++
			}
			if bs%2 == 1 {
				continue
			}
			return k, k+1 < end
		}
		return 0, false
	}
	start := at
	for start > 0 && isEmailLocalRune(norm[start-1]) {
		start--
	}
	if start >= at {
		return 0, false
	}
	return start, true
}

func emailDomainEnd(norm []rune, at int) (int, bool) {
	start := at + 1
	if start >= len(norm) {
		return 0, false
	}
	if norm[start] == '[' {
		j := start + 1
		for j < len(norm) && norm[j] != ']' {
			if norm[j] < 0x20 || norm[j] == 0x7f {
				return 0, false
			}
			j++
		}
		if j < len(norm) && norm[j] == ']' && j > start+1 {
			lit := strings.TrimSpace(string(norm[start+1 : j]))
			if len(lit) > 4 && strings.EqualFold(lit[:4], "ipv6") {
				lit = lit[4:]
				if strings.HasPrefix(lit, ":") {
					lit = lit[1:]
				}
			}
			if net.ParseIP(lit) == nil {
				return 0, false
			}
			return j + 1, true
		}
		return 0, false
	}
	end := start
	for end < len(norm) && isEmailDomainRune(norm[end]) {
		end++
	}
	for end > start && (norm[end-1] == '.' || norm[end-1] == '-') {
		end--
	}
	if end <= start {
		return 0, false
	}
	return end, true
}

func validEmailDomainText(domain string) bool {
	domain = strings.TrimRight(domain, ".-")
	if domain == "" {
		return false
	}
	if strings.HasPrefix(domain, "[") {
		if !strings.HasSuffix(domain, "]") || len(domain) <= 2 {
			return false
		}
		lit := strings.TrimSpace(domain[1 : len(domain)-1])
		if len(lit) > 4 && strings.EqualFold(lit[:4], "ipv6") {
			lit = lit[4:]
			if strings.HasPrefix(lit, ":") {
				lit = lit[1:]
			}
		}
		return net.ParseIP(lit) != nil
	}
	if domain[0] == '-' || domain[0] == '.' {
		return false
	}
	hasDot := false
	asciiOnly := true
	for _, r := range domain {
		if r >= utf8.RuneSelf {
			asciiOnly = false
		}
		if r == '.' {
			hasDot = true
		}
	}
	// Non-ASCII domains require a dot so plain mentions such as "研发@腾讯"
	// are not treated as email addresses. ASCII single-label domains remain
	// PII-shaped to match profile semantics ("user@x").
	if !asciiOnly && !hasDot {
		return false
	}
	return true
}

func scanEmailSpans(norm []rune, used []bool) []piiSpan {
	var spans []piiSpan
	for i := 0; i < len(norm); i++ {
		if norm[i] != '@' || used[i] {
			continue
		}
		start, ok := emailLocalStart(norm, i)
		if !ok {
			continue
		}
		end, ok := emailDomainEnd(norm, i)
		if !ok {
			continue
		}
		local := string(norm[start:i])
		if strings.Contains(local, "***") {
			continue
		}
		domain := string(norm[i+1 : end])
		if !validEmailDomainText(domain) {
			continue
		}
		spans = append(spans, piiSpan{start: start, end: end, kind: 'e'})
		for k := start; k < end; k++ {
			used[k] = true
		}
	}
	return spans
}

func phoneDigitsMatchBytes(digits []byte, hasPlus bool) bool {
	n := len(digits)
	if n == 0 {
		return false
	}
	if n == 11 && digits[0] == '1' && digits[1] >= '3' && digits[1] <= '9' {
		return true
	}
	if n == 12 && digits[0] == '0' && isCNMobileBytes(digits[1:]) {
		return true
	}
	if n == 13 && digits[0] == '8' && digits[1] == '6' && isCNMobileBytes(digits[2:]) {
		return true
	}
	if n == 15 && digits[0] == '0' && digits[1] == '0' && digits[2] == '8' && digits[3] == '6' && isCNMobileBytes(digits[4:]) {
		return true
	}
	return hasPlus && n >= 8 && n <= 15
}

func isCNMobileBytes(digits []byte) bool {
	return len(digits) == 11 && digits[0] == '1' && digits[1] >= '3' && digits[1] <= '9'
}

// dottedPhoneGrouping accepts only phone-shaped dotted groups so dotted
// version numbers such as v1.38.0013.8000 are not mistaken for phones.
func dottedPhoneGrouping(groups []int, total int) bool {
	if len(groups) < 3 {
		return false
	}
	switch total {
	case 11:
		return len(groups) == 3 && groups[0] == 3 && groups[1] == 4 && groups[2] == 4
	case 12:
		return len(groups) == 3 && groups[0] == 4 && groups[1] == 4 && groups[2] == 4
	case 13:
		return (len(groups) == 4 && groups[0] == 2 && groups[1] == 3 && groups[2] == 4 && groups[3] == 4) ||
			(len(groups) == 3 && groups[0] == 5 && groups[1] == 4 && groups[2] == 4)
	case 15:
		return (len(groups) == 4 && groups[0] == 4 && groups[1] == 3 && groups[2] == 4 && groups[3] == 4) ||
			(len(groups) == 3 && groups[0] == 7 && groups[1] == 4 && groups[2] == 4)
	}
	return false
}

// scanPhoneSpans finds phone-shaped tokens in the normalized runes. The whole
// digit token must match (so a 12-digit number is not truncated to its first
// 11 digits) and dotted version-like tokens are suppressed.
func scanPhoneSpans(norm []rune, used []bool) []piiSpan {
	var spans []piiSpan
	for i := 0; i < len(norm); {
		r := norm[i]
		hasPlus := false
		if r == '+' {
			if i > 0 && isASCIIDigit(norm[i-1]) {
				i++
				continue
			}
			hasPlus = true
		} else if isASCIIDigit(r) {
			if i > 0 && isASCIIDigit(norm[i-1]) {
				i++
				continue
			}
		} else {
			i++
			continue
		}
		start := i
		j := i
		if hasPlus {
			j++
		}
		var digits [16]byte
		n := 0
		totalDigits := 0
		lastDigit := -1
		dotOnly := true
		allSingleGroups := true
		groupLen := 0
		firstGroupLen := -1
		sepCount := 0
		var groups [10]int
		groupCount := 0
		for ; j < len(norm); j++ {
			c := norm[j]
			if isASCIIDigit(c) {
				if n < len(digits) {
					digits[n] = byte(c)
					n++
				}
				totalDigits++
				lastDigit = j
				groupLen++
				continue
			}
			if isPhoneSeparatorRune(c) {
				if c != '.' {
					dotOnly = false
				}
				if groupLen > 0 {
					if firstGroupLen < 0 {
						firstGroupLen = groupLen
					}
					if groupLen != 1 {
						allSingleGroups = false
					}
					if groupCount < len(groups) {
						groups[groupCount] = groupLen
					}
					groupCount++
					groupLen = 0
					sepCount++
				}
				continue
			}
			break
		}
		tokenEnd := j
		if groupLen > 0 {
			if firstGroupLen < 0 {
				firstGroupLen = groupLen
			}
			if groupLen != 1 {
				allSingleGroups = false
			}
			if groupCount < len(groups) {
				groups[groupCount] = groupLen
			}
			groupCount++
		}
		if totalDigits > 0 && lastDigit >= 0 && totalDigits <= 15 && n == totalDigits && phoneDigitsMatchBytes(digits[:n], hasPlus) {
			suppress := false
			gcount := groupCount
			if gcount > len(groups) {
				gcount = len(groups)
			}
			if dotOnly && sepCount > 0 && !hasPlus && !dottedPhoneGrouping(groups[:gcount], n) {
				suppress = true
			}
			if dotOnly && allSingleGroups && sepCount >= 3 {
				suppress = true
			}
			if dotOnly && sepCount >= 3 && firstGroupLen == 1 {
				suppress = true
			}
			if dotOnly && sepCount >= 1 && start > 0 && isASCIILetter(norm[start-1]) {
				suppress = true
			}
			if !suppress {
				overlap := false
				for k := start; k <= lastDigit; k++ {
					if used[k] {
						overlap = true
						break
					}
				}
				if !overlap {
					spans = append(spans, piiSpan{start: start, end: lastDigit + 1, kind: 'p'})
					for k := start; k <= lastDigit; k++ {
						used[k] = true
					}
				}
			}
		}
		if tokenEnd <= i {
			i++
		} else {
			i = tokenEnd
		}
	}
	return spans
}

func findPIISpans(value string) ([]piiSpan, []rune, []rune, []int) {
	if !mayContainPII(value) {
		return nil, nil, nil, nil
	}
	orig := []rune(value)
	norm, origIdx := normalizeForPIIScanWithMap(orig)
	used := make([]bool, len(norm))
	spans := scanEmailSpans(norm, used)
	spans = append(spans, scanPhoneSpans(norm, used)...)
	sort.Slice(spans, func(i, j int) bool { return spans[i].start < spans[j].start })
	return spans, orig, norm, origIdx
}

func maskedEmail(norm []rune, start, end int) string {
	at := -1
	for i := start; i < end; i++ {
		if norm[i] == '@' {
			at = i
			break
		}
	}
	if at <= start || at >= end-1 {
		return "***"
	}
	local := norm[start:at]
	if len(local) >= 2 && ((local[0] == '"' && local[len(local)-1] == '"') || (local[0] == '\'' && local[len(local)-1] == '\'')) {
		local = local[1 : len(local)-1]
	}
	if len(local) == 0 {
		return "***"
	}
	head := local[0]
	if head == '"' || head == '\'' {
		for _, r := range local {
			if r != '"' && r != '\'' {
				head = r
				break
			}
		}
	}
	domain := string(norm[at+1 : end])
	return string(head) + "***@" + domain
}

func maskedPhone(norm []rune, start, end int) string {
	digits := make([]byte, 0, 16)
	for i := start; i < end; i++ {
		if isASCIIDigit(norm[i]) {
			digits = append(digits, byte(norm[i]))
		}
	}
	d := string(digits)
	switch {
	case strings.HasPrefix(d, "0086") && len(d) == 15 && isCNMobileBytes([]byte(d[4:])):
		d = d[4:]
	case strings.HasPrefix(d, "86") && len(d) == 13 && isCNMobileBytes([]byte(d[2:])):
		d = d[2:]
	case strings.HasPrefix(d, "0") && len(d) == 12 && isCNMobileBytes([]byte(d[1:])):
		d = d[1:]
	}
	if len(d) >= 11 {
		return d[:3] + "****" + d[len(d)-4:]
	}
	if len(d) >= 7 {
		return d[:2] + "****" + d[len(d)-4:]
	}
	return "***"
}

func maskPIIValue(value string) string {
	spans, orig, norm, origIdx := findPIISpans(value)
	if len(spans) == 0 {
		return value
	}
	var b strings.Builder
	pos := 0
	for _, sp := range spans {
		if sp.start < 0 || sp.end <= sp.start || sp.end > len(origIdx) {
			continue
		}
		startOrig := origIdx[sp.start]
		endOrig := origIdx[sp.end-1] + 1
		if startOrig < pos || endOrig <= startOrig || endOrig > len(orig) {
			continue
		}
		b.WriteString(string(orig[pos:startOrig]))
		if sp.kind == 'e' {
			b.WriteString(maskedEmail(norm, sp.start, sp.end))
		} else {
			b.WriteString(maskedPhone(norm, sp.start, sp.end))
		}
		pos = endOrig
	}
	b.WriteString(string(orig[pos:]))
	return b.String()
}

// IsPIIIdentifier reports whether value contains a raw email address or phone
// number, including embedded/prefixed, quoted-local, IP-literal and full-width
// forms. Previously masked forms are not considered raw PII so repeated
// sanitization is idempotent.
func IsPIIIdentifier(value string) bool {
	v := strings.TrimSpace(value)
	if v == "" {
		return false
	}
	if profile.IsWorkBuddyUID(v) {
		return false
	}
	if !mayContainPII(v) {
		return false
	}
	spans, _, _, _ := findPIISpans(v)
	return len(spans) > 0
}

// MaskPIIIdentifier masks email/phone occurrences (whole or embedded) for
// display while leaving identifiers such as WorkBuddy UUIDs and dates
// untouched.
func MaskPIIIdentifier(value string) string {
	v := strings.TrimSpace(value)
	if v == "" {
		return ""
	}
	if profile.IsWorkBuddyUID(v) {
		return v
	}
	if !mayContainPII(v) {
		return v
	}
	return maskPIIValue(v)
}

// RedactPII masks raw email/phone substrings in free-form text such as error
// messages without trimming surrounding whitespace.
func RedactPII(value string) string {
	if value == "" {
		return ""
	}
	if profile.IsWorkBuddyUID(strings.TrimSpace(value)) {
		return value
	}
	if !mayContainPII(value) {
		return value
	}
	return maskPIIValue(value)
}

// SanitizeIdentityValue returns "" for values containing raw email/phone
// substrings so callers never persist them into identity fields or labels.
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
