package server

import (
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/wnddd839/codebuddy-proxy/internal/httputil"
)

// readOptionalAdminJSON parses an admin JSON body, treating an empty body as
// "no fields set" while rejecting malformed JSON or oversized bodies.
func (s *Server) readOptionalAdminJSON(r *http.Request, dst any) error {
	err := httputil.ReadJSONLimited(r, dst, s.maxJSONBodyBytes)
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

func normalizeAdminPoolSite(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "domestic", "cn", "china", "internal":
		return "domestic", true
	case "global", "international", "intl":
		return "global", true
	default:
		return "", false
	}
}

func normalizeAdminPoolProduct(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "codebuddy":
		return "codebuddy", true
	case "workbuddy", "wb", "ide":
		return "workbuddy", true
	default:
		return "", false
	}
}
