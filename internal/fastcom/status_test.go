package fastcom

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// An error page is not a speed test, and must not be requested in a tight loop.
func TestErrorPagesAreNotMeasured(t *testing.T) {
	var requests atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(strings.Repeat("denied ", 1000)))
	}))
	defer server.Close()

	c := &Client{httpClient: server.Client(), urls: []string{server.URL}}

	for name, run := range map[string]func(context.Context, time.Duration) (float64, error){
		"download": c.runDownloadTest,
		"upload":   c.runUploadTest,
	} {
		requests.Store(0)

		if mbps, err := run(context.Background(), time.Second); err == nil {
			t.Errorf("%s: %.2f Mbps measured from error pages", name, mbps)
		}

		if got := requests.Load(); got > 10 {
			t.Errorf("%s: %d requests in a second, want a pause between failures", name, got)
		}
	}
}
