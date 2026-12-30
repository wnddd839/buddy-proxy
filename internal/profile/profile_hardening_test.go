package profile

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func hardeningResponse(status int, header http.Header, body string) *http.Response {
	if header == nil {
		header = make(http.Header)
	}
	return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(body))}
}

func TestFetch429HonorsLongRetryAfterWithoutReadingErrorBody(t *testing.T) {
	calls := 0
	client := testClient(func(r *http.Request) (*http.Response, error) {
		calls++
		h := make(http.Header)
		h.Set("Retry-After", "5")
		return hardeningResponse(http.StatusTooManyRequests, h, strings.Repeat("x", maxResponseBytes+16)), nil
	})
	start := time.Now()
	_, err := Fetch(context.Background(), FetchRequest{Site: "global", BearerToken: "tok", UserID: "u-1", HTTPClient: client})
	if err == nil {
		t.Fatal("expected 429 error")
	}
	pe, ok := err.(*Error)
	if !ok || pe.Code != CodeUpstreamHTTP || pe.HTTPStatus != http.StatusTooManyRequests || pe.RetryAfter != 5*time.Second {
		t.Fatalf("err = %#v", err)
	}
	if calls != 1 {
		t.Fatalf("calls = %d want 1 (Retry-After > cap)", calls)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("long Retry-After blocked request: %v", time.Since(start))
	}
}

func TestFetchRejectsOversizedSuccessBody(t *testing.T) {
	calls := 0
	client := testClient(func(r *http.Request) (*http.Response, error) {
		calls++
		return hardeningResponse(http.StatusOK, nil, strings.Repeat("x", maxResponseBytes+16)), nil
	})
	_, err := Fetch(context.Background(), FetchRequest{Site: "global", BearerToken: "tok", UserID: "u-1", HTTPClient: client})
	pe, ok := err.(*Error)
	if !ok || pe.Code != CodeInvalidResponse || !strings.Contains(pe.Message, "too large") {
		t.Fatalf("err = %#v", err)
	}
	if calls != 1 {
		t.Fatalf("calls = %d", calls)
	}
}

func TestFetchRejectsTooManyRows(t *testing.T) {
	rows := make([]string, maxProfileRows+1)
	for i := range rows {
		rows[i] = `{"uid":"u-1","nickname":"n"}`
	}
	body := `{"code":0,"data":{"accounts":[` + strings.Join(rows, ",") + `]}}`
	client := testClient(func(r *http.Request) (*http.Response, error) {
		return hardeningResponse(http.StatusOK, nil, body), nil
	})
	_, err := Fetch(context.Background(), FetchRequest{Site: "global", BearerToken: "tok", UserID: "u-1", HTTPClient: client})
	pe, ok := err.(*Error)
	if !ok || pe.Code != CodeInvalidResponse || !strings.Contains(pe.Message, "too many") {
		t.Fatalf("err = %#v", err)
	}
}

func TestFetch5xxLongRetryAfterSkipsRetryQuickly(t *testing.T) {
	calls := 0
	client := testClient(func(r *http.Request) (*http.Response, error) {
		calls++
		h := make(http.Header)
		h.Set("Retry-After", "3600")
		return hardeningResponse(http.StatusServiceUnavailable, h, `{}`), nil
	})
	start := time.Now()
	_, err := Fetch(context.Background(), FetchRequest{Site: "global", BearerToken: "tok", UserID: "u-1", HTTPClient: client})
	pe, ok := err.(*Error)
	if !ok || pe.Code != CodeUpstreamHTTP || pe.HTTPStatus != http.StatusServiceUnavailable || pe.RetryAfter != time.Hour {
		t.Fatalf("err = %#v", err)
	}
	if calls != 1 {
		t.Fatalf("calls = %d want 1", calls)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("retry-after blocked request: %v", time.Since(start))
	}
}

func TestFetchDropsDisplayNamesWithControlCharacters(t *testing.T) {
	body := `{"code":0,"data":{"accounts":[{"uid":"u-9","nickname":"bad\nname","displayName":"zero\u200bwidth","enterpriseUserName":"esc\u001b[31m"}]}}`
	p, err := Parse([]byte(body), FetchRequest{UserID: "u-9"}, true)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if p.Nickname != "" || p.DisplayName != "" || p.EnterpriseUserName != "" {
		t.Fatalf("control display names leaked: %q/%q/%q", p.Nickname, p.DisplayName, p.EnterpriseUserName)
	}
}
