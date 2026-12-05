package server

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func TestUsageRecordsWireReasoningEffortOnEachAttempt(t *testing.T) {
	srv := testServer(t, false, "", "")
	seedTwoDomestic(t, srv)
	var sent []string
	srv.Svc.Provider.HTTP = &http.Client{Transport: reviewTransportFunc(func(req *http.Request) (*http.Response, error) {
		header := http.Header{"Content-Type": {"application/json"}}
		body := `{"models":[{"id":"test-model","reasoning":{"supportedEfforts":["high","xhigh"],"defaultEffort":"xhigh"}}]}`
		if strings.Contains(req.URL.Path, "chat") {
			var payload struct {
				Effort string `json:"reasoning_effort"`
			}
			if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
				return nil, err
			}
			sent = append(sent, payload.Effort)
			header.Set("Content-Type", "text/event-stream")
			body = "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n"
			if len(sent) == 1 && payload.Effort != "" {
				body = "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"
			}
		}
		return &http.Response{StatusCode: http.StatusOK, Header: header, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	if _, err := srv.Svc.ListModels(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		clientEffort string
		want         []string
	}{
		{"max", []string{"xhigh", "xhigh"}},
		{"", []string{""}},
	} {
		sent = sent[:0]
		rec := doRequest(srv, newAuthRequest(http.MethodPost, "/v1/chat/completions",
			`{"model":"test-model","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"`+tc.clientEffort+`"}`, ""))
		if rec.Code != http.StatusOK || !slices.Equal(sent, tc.want) {
			t.Fatalf("want upstream efforts %q, got %q; status=%d body=%s", tc.want, sent, rec.Code, rec.Body.String())
		}
		rec = doAdminGet(t, srv, "/direct-admin/api/usage?range=all&limit=1")
		var usage struct {
			Requests []struct {
				ReasoningEffort          string   `json:"reasoningEffort"`
				ReasoningTier            string   `json:"reasoningTier"`
				UpstreamReasoningEfforts []string `json:"upstreamReasoningEfforts"`
			} `json:"requests"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &usage); err != nil {
			t.Fatal(err)
		}
		if len(usage.Requests) != 1 || usage.Requests[0].ReasoningEffort != tc.clientEffort ||
			usage.Requests[0].ReasoningTier != sent[len(sent)-1] || !slices.Equal(usage.Requests[0].UpstreamReasoningEfforts, sent) {
			t.Fatalf("usage must match upstream efforts %q: %s", sent, rec.Body.String())
		}
	}
}
