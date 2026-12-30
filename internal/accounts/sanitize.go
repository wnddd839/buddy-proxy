package accounts

import (
	"reflect"
	"strings"
	"time"
)

// IdentitySanitizeChange lists the fields touched for one account.
type IdentitySanitizeChange struct {
	AccountID string   `json:"accountId"`
	Fields    []string `json:"fields"`
}

// IdentitySanitizeResult is the aggregate response for identity cleanup.
type IdentitySanitizeResult struct {
	OK           bool                     `json:"ok"`
	DryRun       bool                     `json:"dryRun"`
	Scanned      int                      `json:"scanned"`
	Updated      int                      `json:"updated"`
	Skipped      int                      `json:"skipped"`
	NeedsProfile int                      `json:"needsProfile,omitempty"`
	Changes      []IdentitySanitizeChange `json:"changes"`
}

// SanitizeAccountIdentities removes raw email/phone values from an account's
// identity and display fields without touching its credentials or Profile.
// Accounts whose PII userId has no Profile.UID are skipped (needsProfile) so
// de-duplication never receives an empty identity.
func SanitizeAccountIdentities(account Account) (Account, []string, bool) {
	out := cloneAccount(account)
	profileUID := ""
	profileNickname := ""
	if out.Profile != nil {
		profileUID = strings.TrimSpace(out.Profile.UID)
		profileNickname = strings.TrimSpace(out.Profile.Nickname)
	}
	needsProfile := false
	var fields []string
	if IsPIIIdentifier(out.AuthStatus.UserID) {
		if profileUID == "" || IsPIIIdentifier(profileUID) {
			// Keep the UserID protection until Profile.UID is available, but
			// still clean every other display field below.
			needsProfile = true
		} else {
			out.AuthStatus.UserID = profileUID
			fields = append(fields, "authStatus.userId")
		}
	}
	usableNickname := ""
	if profileNickname != "" && !IsPIIIdentifier(profileNickname) {
		usableNickname = profileNickname
	}
	if IsPIIIdentifier(out.AuthStatus.UserName) {
		out.AuthStatus.UserName = usableNickname
		fields = append(fields, "authStatus.userName")
	}
	if IsPIIIdentifier(out.AuthStatus.UserNickname) {
		out.AuthStatus.UserNickname = usableNickname
		fields = append(fields, "authStatus.userNickname")
	}
	if IsPIIIdentifier(out.Label) && !isAlreadyMaskedIdentifier(out.Label) {
		out.Label = MaskPIIIdentifier(out.Label)
		fields = append(fields, "label")
	}
	if out.Profile != nil {
		if IsPIIIdentifier(out.Profile.Nickname) && !isAlreadyMaskedIdentifier(out.Profile.Nickname) {
			out.Profile.Nickname = MaskPIIIdentifier(out.Profile.Nickname)
			fields = append(fields, "profile.nickname")
		}
		for i := range out.Profile.Identities {
			if IsPIIIdentifier(out.Profile.Identities[i].Nickname) && !isAlreadyMaskedIdentifier(out.Profile.Identities[i].Nickname) {
				out.Profile.Identities[i].Nickname = MaskPIIIdentifier(out.Profile.Identities[i].Nickname)
				fields = append(fields, "profile.identities.nickname")
			}
		}
		for i := range out.Profile.Accounts {
			if IsPIIIdentifier(out.Profile.Accounts[i].Nickname) && !isAlreadyMaskedIdentifier(out.Profile.Accounts[i].Nickname) {
				out.Profile.Accounts[i].Nickname = MaskPIIIdentifier(out.Profile.Accounts[i].Nickname)
				fields = append(fields, "profile.identities.nickname")
			}
		}
	}
	if len(fields) == 0 {
		return account, nil, needsProfile
	}
	return out, dedupeFields(fields), needsProfile
}

func dedupeFields(fields []string) []string {
	seen := make(map[string]bool, len(fields))
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		if !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	return out
}

// isAlreadyMaskedIdentifier reports whether value is a previously masked
// email/phone (e.g. a***@example.com or 138****8000) so repeated sanitize runs
// are idempotent and never treat masked output as fresh raw PII.
func isAlreadyMaskedIdentifier(value string) bool {
	v := strings.TrimSpace(value)
	if v == "" {
		return false
	}
	if at := strings.LastIndex(v, "@"); at > 0 && strings.Contains(v[:at], "***") {
		return true
	}
	return strings.Contains(v, "****")
}

// SanitizeIdentities scans the pool and optionally persists all identity
// cleanups in a single write. dryRun leaves memory and disk untouched. If the
// single persist fails, memory is rolled back to the pre-sanitize snapshot
// (conditional on accounts not having been concurrently changed).
func (p *Pool) SanitizeIdentities(dryRun bool) (IdentitySanitizeResult, Store, error) {
	result := IdentitySanitizeResult{OK: true, DryRun: dryRun, Changes: []IdentitySanitizeChange{}}
	if p == nil {
		return result, EmptyStore(), ErrAccountNotFound
	}
	p.mu.Lock()
	if err := p.ensureLoadedLocked(); err != nil {
		p.mu.Unlock()
		return result, Store{}, err
	}
	now := time.Now().UnixMilli()
	var previousAccounts map[string]Account
	if !dryRun {
		previousAccounts = make(map[string]Account)
	}
	for i := range p.mem.Accounts {
		result.Scanned++
		cleaned, fields, needsProfile := SanitizeAccountIdentities(p.mem.Accounts[i])
		if needsProfile {
			result.Skipped++
			result.NeedsProfile++
			if len(fields) == 0 {
				continue
			}
		}
		if len(fields) == 0 {
			continue
		}
		result.Updated++
		result.Changes = append(result.Changes, IdentitySanitizeChange{AccountID: p.mem.Accounts[i].ID, Fields: fields})
		if !dryRun {
			previousAccounts[p.mem.Accounts[i].ID] = cloneAccount(p.mem.Accounts[i])
			cleaned.UpdatedAt = now
			p.mem.Accounts[i] = cleaned
		}
	}
	if dryRun || result.Updated == 0 {
		out := cloneStore(p.mem)
		p.mu.Unlock()
		return result, out, nil
	}
	p.mem = NormalizeStore(p.mem)
	p.gen++
	snap := cloneStore(p.mem)
	applied := make(map[string]Account, len(previousAccounts))
	for _, account := range snap.Accounts {
		if _, ok := previousAccounts[account.ID]; ok {
			applied[account.ID] = cloneAccount(account)
		}
	}
	p.mu.Unlock()
	if err := p.persist(false); err != nil {
		p.kickFlush()
		p.mu.Lock()
		for i := range p.mem.Accounts {
			id := p.mem.Accounts[i].ID
			prev, ok := previousAccounts[id]
			if !ok {
				continue
			}
			if target, changed := applied[id]; changed && reflect.DeepEqual(p.mem.Accounts[i], target) {
				p.mem.Accounts[i] = cloneAccount(prev)
			}
		}
		out := cloneStore(p.mem)
		p.mu.Unlock()
		result.OK = false
		return result, out, err
	}
	return result, snap, nil
}
