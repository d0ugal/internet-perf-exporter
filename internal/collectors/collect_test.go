package collectors

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/d0ugal/promexporter/app"
	promexporter_config "github.com/d0ugal/promexporter/config"
	promexporter_metrics "github.com/d0ugal/promexporter/metrics"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"internet-perf-exporter/internal/config"
	"internet-perf-exporter/internal/metrics"
)

type fakeBackend struct {
	result *TestResult
	err    error
	ran    int
}

func (f *fakeBackend) Name() string    { return "speedtest" }
func (f *fakeBackend) IsEnabled() bool { return true }

func (f *fakeBackend) RunTest(context.Context, config.BackendConfig) (*TestResult, error) {
	f.ran++
	return f.result, f.err
}

func testCollector(backend Backend) *SpeedtestCollector {
	base := promexporter_metrics.NewRegistry("internet-perf-test")
	testApp := app.New("internet-perf-test").
		WithConfig(&promexporter_config.BaseConfig{}).
		WithMetrics(base).
		Build()

	sc := NewSpeedtestCollector(&config.Config{}, metrics.NewInternetRegistry(base), testApp)
	sc.backend = backend

	return sc
}

func result(server string) *TestResult {
	return &TestResult{Backend: "speedtest", ServerID: server, ServerLocation: server, DownloadMbps: 100, Success: true}
}

func TestFailedTestClearsSuccess(t *testing.T) {
	backend := &fakeBackend{result: result("1")}
	sc := testCollector(backend)

	sc.collect(context.Background(), config.BackendConfig{})

	backend.result, backend.err = nil, errors.New("boom")

	sc.collect(context.Background(), config.BackendConfig{})

	if n := testutil.CollectAndCount(sc.metrics.TestSuccess); n != 1 {
		t.Fatalf("test_success series = %d, want 1", n)
	}

	if got := testutil.ToFloat64(sc.metrics.TestSuccess.WithLabelValues("speedtest", "1", "1")); got != 0 {
		t.Errorf("test_success = %v, want 0", got)
	}
}

func TestNewServerReplacesOldSeries(t *testing.T) {
	backend := &fakeBackend{result: result("1")}
	sc := testCollector(backend)

	sc.collect(context.Background(), config.BackendConfig{})

	backend.result = result("2")

	sc.collect(context.Background(), config.BackendConfig{})

	if n := testutil.CollectAndCount(sc.metrics.DownloadSpeedMbps); n != 1 {
		t.Errorf("download series = %d, want 1", n)
	}
}

func TestWaitsForOtherBackend(t *testing.T) {
	backend := &fakeBackend{result: result("1")}
	sc := testCollector(backend)

	coordinator := GetCoordinator()
	if !coordinator.TryLock() {
		t.Fatal("coordinator already locked")
	}

	done := make(chan struct{})

	go func() {
		sc.collect(context.Background(), config.BackendConfig{})
		close(done)
	}()

	time.Sleep(50 * time.Millisecond)
	coordinator.Unlock()
	<-done

	if backend.ran != 1 {
		t.Errorf("test ran %d times, want 1 after the other finished", backend.ran)
	}
}
