package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// blockingRewriteTransport blocks probe and billing requests until released so
// the test can prove fresh=1 runs both upstream refreshes concurrently.
type blockingRewriteTransport struct {
	inner          *adminCreditsTransport
	delay          time.Duration
	probeStarted   chan struct{}
	billingStarted chan struct{}
	release        chan struct{}
	probeOnce      sync.Once
	billingOnce    sync.Once
	probes         atomic.Int32
}

func (t *blockingRewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if strings.Contains(req.URL.Path, "get-user-resource") || strings.Contains(req.URL.Path, "get-dosage-notify") {
		if strings.Contains(req.URL.Path, "get-user-resource") {
			t.billingOnce.Do(func() { close(t.billingStarted) })
		}
	} else {
		t.probes.Add(1)
		t.probeOnce.Do(func() { close(t.probeStarted) })
	}
	<-t.release
	if t.delay > 0 {
		time.Sleep(t.delay)
	}
	return t.inner.RoundTrip(req)
}

func TestAdminStatusFreshRefreshesProbeAndBillingConcurrently(t *testing.T) {
	srv := testServer(t, false, "", "")
	seedBothSites(t, srv)
	transport := &blockingRewriteTransport{
		inner:          &adminCreditsTransport{remaining: 77},
		probeStarted:   make(chan struct{}),
		billingStarted: make(chan struct{}),
		release:        make(chan struct{}),
	}
	srv.Svc.Provider.HTTP = &http.Client{Transport: transport}

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:32126/direct-admin/api/status?fresh=1", nil)
		rec := httptest.NewRecorder()
		srv.HTTP.Handler.ServeHTTP(rec, req)
		done <- rec
	}()
	timeout := time.After(2 * time.Second)
	for _, ch := range []struct {
		name string
		ch   chan struct{}
	}{{"probe", transport.probeStarted}, {"billing", transport.billingStarted}} {
		select {
		case <-ch.ch:
		case <-timeout:
			close(transport.release)
			<-done
			t.Fatalf("fresh status did not start %s refresh concurrently", ch.name)
		}
	}
	close(transport.release)
	var rec *httptest.ResponseRecorder
	select {
	case rec = <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("fresh status request did not finish")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if transport.probes.Load() == 0 || transport.inner.billingCount() == 0 {
		t.Fatalf("fresh=1 must hit both probe (%d) and billing (%d)", transport.probes.Load(), transport.inner.billingCount())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"creditsRefreshed":true`) || !strings.Contains(body, `"remaining":77`) {
		t.Fatalf("fresh response missing refreshed fields: %s", body)
	}
}
