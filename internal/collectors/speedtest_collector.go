package collectors

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/d0ugal/promexporter/app"
	"github.com/d0ugal/promexporter/tracing"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/showwin/speedtest-go/speedtest"
	"go.opentelemetry.io/otel/attribute"
	"internet-perf-exporter/internal/config"
	"internet-perf-exporter/internal/metrics"
)

// SpeedtestCollector manages speedtest.net tests
type SpeedtestCollector struct {
	config  *config.Config
	metrics *metrics.InternetRegistry
	app     *app.App
	backend Backend
}

// NewSpeedtestCollector creates a new speedtest collector
func NewSpeedtestCollector(cfg *config.Config, registry *metrics.InternetRegistry, app *app.App) *SpeedtestCollector {
	backend := &SpeedtestBackend{}

	return &SpeedtestCollector{
		config:  cfg,
		metrics: registry,
		app:     app,
		backend: backend,
	}
}

// Stop stops the collector
func (sc *SpeedtestCollector) Stop() {
	// No cleanup needed
}

// Start starts the collector
func (sc *SpeedtestCollector) Start(ctx context.Context) {
	backendCfg, exists := sc.config.Backends["speedtest"]
	if !exists || !backendCfg.Enabled {
		slog.Info("Speedtest backend not enabled, skipping collector")
		return
	}

	go sc.run(ctx, backendCfg)
}

func (sc *SpeedtestCollector) run(ctx context.Context, backendCfg config.BackendConfig) {
	interval := backendCfg.Interval.Duration
	if interval == 0 {
		interval = time.Hour
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	// Initial collection
	sc.collect(ctx, backendCfg)

	for {
		select {
		case <-ctx.Done():
			slog.Info("Speedtest collector stopped")
			return
		case <-ticker.C:
			sc.collect(ctx, backendCfg)
		}
	}
}

func (sc *SpeedtestCollector) collect(ctx context.Context, backendCfg config.BackendConfig) {
	// Only one test runs at a time
	coordinator := GetCoordinator()

	// Wait for any other backend's test to finish first
	if !coordinator.Lock(ctx) {
		return
	}

	// Ensure we unlock even if there's an error
	defer coordinator.Unlock()

	startTime := time.Now()
	interval := int(backendCfg.Interval.Seconds())

	// Create span for collection
	tracer := sc.app.GetTracer()

	var collectorSpan *tracing.CollectorSpan

	if tracer != nil && tracer.IsEnabled() {
		collectorSpan = tracer.NewCollectorSpan(ctx, "speedtest-collector", "collect-speedtest")

		ctx = collectorSpan.Context()
		defer collectorSpan.End()
	}

	slog.Info("Starting speedtest collection")

	result, err := sc.backend.RunTest(ctx, backendCfg)

	duration := time.Since(startTime).Seconds()

	if err != nil {
		slog.Error("Speedtest collection failed", "error", err)
		sc.metrics.CollectionFailed.With(prometheus.Labels{
			"backend":          "speedtest",
			"interval_seconds": fmt.Sprintf("%d", interval),
		}).Inc()

		recordFailure(sc.metrics, "speedtest")

		if collectorSpan != nil {
			collectorSpan.RecordError(err)
		}

		return
	}

	// Record metrics
	labels := prometheus.Labels{
		"backend":         result.Backend,
		"server_id":       result.ServerID,
		"server_location": result.ServerLocation,
	}

	dropOtherServers(sc.metrics, labels)

	sc.metrics.DownloadSpeedMbps.With(labels).Set(result.DownloadMbps)
	sc.metrics.UploadSpeedMbps.With(labels).Set(result.UploadMbps)

	// Only set latency if we have a valid value (skip 0 to avoid false outage alerts)
	if result.LatencyMs > 0 {
		sc.metrics.LatencyMs.With(labels).Observe(result.LatencyMs)
	}
	// A jitter of 0 is a real measurement
	sc.metrics.JitterMs.With(labels).Set(result.JitterMs)

	// Packet loss is negative when it was not measured
	if result.PacketLossPct >= 0 {
		sc.metrics.PacketLossPct.With(labels).Set(result.PacketLossPct)
	}

	sc.metrics.TestDurationSeconds.With(labels).Observe(result.TestDurationSec)

	if result.Success {
		sc.metrics.TestSuccess.With(labels).Set(1)
	} else {
		sc.metrics.TestSuccess.With(labels).Set(0)
		sc.metrics.TestFailedTotal.With(prometheus.Labels{
			"backend": "speedtest",
			"reason":  "test_failed",
		}).Inc()
	}

	// Server info
	infoLabels := prometheus.Labels{
		"backend":         result.Backend,
		"server_id":       result.ServerID,
		"server_location": result.ServerLocation,
		"server_name":     result.ServerName,
		"server_country":  result.ServerCountry,
	}
	sc.metrics.ServerInfo.With(infoLabels).Set(1)

	// Collection metrics
	collectionLabels := prometheus.Labels{
		"backend":          "speedtest",
		"interval_seconds": fmt.Sprintf("%d", interval),
	}
	sc.metrics.CollectionDuration.With(collectionLabels).Set(duration)
	sc.metrics.CollectionSuccess.With(collectionLabels).Inc()
	sc.metrics.CollectionTimestampGauge.With(collectionLabels).Set(float64(time.Now().Unix()))
	sc.metrics.CollectionIntervalGauge.With(prometheus.Labels{
		"backend": "speedtest",
	}).Set(float64(interval))

	slog.Info("Speedtest collection completed",
		"download_mbps", result.DownloadMbps,
		"upload_mbps", result.UploadMbps,
		"latency_ms", result.LatencyMs,
		"jitter_ms", result.JitterMs,
		"packet_loss_pct", result.PacketLossPct,
		"duration_seconds", duration)

	if collectorSpan != nil {
		collectorSpan.SetAttributes(
			attribute.Float64("download.mbps", result.DownloadMbps),
			attribute.Float64("upload.mbps", result.UploadMbps),
			attribute.Float64("latency.ms", result.LatencyMs),
			attribute.Float64("jitter.ms", result.JitterMs),
			attribute.Float64("packet_loss.pct", result.PacketLossPct),
			attribute.Float64("duration.seconds", duration),
		)
		collectorSpan.AddEvent("collection_completed")
	}
}

// milliseconds converts without dropping the fraction, which is most of the
// value on a fast connection.
func milliseconds(d time.Duration) float64 {
	return float64(d) / float64(time.Millisecond)
}

// selectServer picks the configured server, or the closest one if none is
// configured. The list holds only nearby servers, so a server chosen by id is
// looked up when it is not there, rather than testing against another.
func selectServer(
	servers speedtest.Servers, cfg *config.SpeedtestConfig, fetch func(id string) (*speedtest.Server, error),
) (*speedtest.Server, error) {
	if cfg == nil {
		return servers[0], nil
	}

	if cfg.ServerID > 0 {
		id := fmt.Sprintf("%d", cfg.ServerID)

		for _, server := range servers {
			if server.ID == id {
				return server, nil
			}
		}

		server, err := fetch(id)
		if err != nil {
			return nil, fmt.Errorf("find speedtest server %s: %w", id, err)
		}

		return server, nil
	}

	for _, server := range servers {
		if cfg.ServerName != "" && server.Name == cfg.ServerName {
			return server, nil
		}

		if cfg.ServerName == "" && cfg.ServerCountry != "" && server.Country == cfg.ServerCountry {
			return server, nil
		}
	}

	if cfg.ServerName != "" || cfg.ServerCountry != "" {
		slog.Warn("No nearby speedtest server matches, using the closest",
			"server_name", cfg.ServerName, "server_country", cfg.ServerCountry)
	}

	return servers[0], nil
}

// SpeedtestBackend implements the Backend interface for speedtest.net
type SpeedtestBackend struct{}

func (sb *SpeedtestBackend) Name() string {
	return "speedtest"
}

func (sb *SpeedtestBackend) IsEnabled() bool {
	return true
}

func (sb *SpeedtestBackend) RunTest(ctx context.Context, cfg config.BackendConfig) (*TestResult, error) {
	// Create a context with timeout if configured
	testCtx := ctx

	if cfg.Timeout.Duration > 0 {
		var cancel context.CancelFunc

		testCtx, cancel = context.WithTimeout(ctx, cfg.Timeout.Duration)
		defer cancel()
	}

	// Fetch server list
	serverList, err := speedtest.FetchServerListContext(testCtx)
	if err != nil {
		return &TestResult{
			Backend:        "speedtest",
			ServerID:       "0",
			ServerLocation: "unknown",
			ServerName:     "unknown",
			ServerCountry:  "unknown",
			Success:        false,
			Error:          fmt.Errorf("failed to fetch server list: %w", err),
		}, err
	}

	if len(serverList) == 0 {
		return &TestResult{
			Backend:        "speedtest",
			ServerID:       "0",
			ServerLocation: "unknown",
			ServerName:     "unknown",
			ServerCountry:  "unknown",
			Success:        false,
			Error:          fmt.Errorf("no servers available"),
		}, fmt.Errorf("no servers available")
	}

	targetServer, err := selectServer(serverList, cfg.Speedtest, func(id string) (*speedtest.Server, error) {
		return speedtest.New().FetchServerByIDContext(testCtx, id)
	})
	if err != nil {
		return nil, err
	}

	slog.Debug("Using speedtest server",
		"server_id", targetServer.ID,
		"server_name", targetServer.Name,
		"server_country", targetServer.Country,
		"distance", targetServer.Distance)

	startTime := time.Now()

	// Test latency (ping) with context
	var latency time.Duration

	err = targetServer.PingTestContext(testCtx, func(result time.Duration) {
		latency = result
	})
	if err != nil {
		// Reset DataManager even on error to prevent memory accumulation
		if targetServer.Context != nil && targetServer.Context.Manager != nil {
			targetServer.Context.Reset()
		}

		return &TestResult{
			Backend:         "speedtest",
			ServerID:        targetServer.ID,
			ServerLocation:  targetServer.Name,
			ServerName:      targetServer.Name,
			ServerCountry:   targetServer.Country,
			LatencyMs:       milliseconds(latency),
			TestDurationSec: time.Since(startTime).Seconds(),
			Success:         false,
			Error:           fmt.Errorf("ping test failed: %w", err),
		}, err
	}

	latencyMs := milliseconds(latency)

	// Reset DataManager to clear accumulated chunks from ping test
	if targetServer.Context != nil && targetServer.Context.Manager != nil {
		targetServer.Context.Reset()
	}

	// Run download test with context
	err = targetServer.DownloadTestContext(testCtx)
	if err != nil {
		// Reset DataManager even on error to prevent memory accumulation
		if targetServer.Context != nil && targetServer.Context.Manager != nil {
			targetServer.Context.Reset()
		}

		return &TestResult{
			Backend:         "speedtest",
			ServerID:        targetServer.ID,
			ServerLocation:  targetServer.Name,
			ServerName:      targetServer.Name,
			ServerCountry:   targetServer.Country,
			LatencyMs:       latencyMs,
			TestDurationSec: time.Since(startTime).Seconds(),
			Success:         false,
			Error:           fmt.Errorf("download test failed: %w", err),
		}, err
	}

	// Use the ByteRate.Mbps() method for accurate conversion
	downloadMbps := targetServer.DLSpeed.Mbps()

	// Reset DataManager to clear accumulated chunks from download test
	if targetServer.Context != nil && targetServer.Context.Manager != nil {
		targetServer.Context.Reset()
	}

	// Run upload test with context
	err = targetServer.UploadTestContext(testCtx)
	if err != nil {
		// Reset DataManager even on error to prevent memory accumulation
		if targetServer.Context != nil && targetServer.Context.Manager != nil {
			targetServer.Context.Reset()
		}

		return &TestResult{
			Backend:         "speedtest",
			ServerID:        targetServer.ID,
			ServerLocation:  targetServer.Name,
			ServerName:      targetServer.Name,
			ServerCountry:   targetServer.Country,
			DownloadMbps:    downloadMbps,
			LatencyMs:       latencyMs,
			TestDurationSec: time.Since(startTime).Seconds(),
			Success:         false,
			Error:           fmt.Errorf("upload test failed: %w", err),
		}, err
	}

	// Use the ByteRate.Mbps() method for accurate conversion
	uploadMbps := targetServer.ULSpeed.Mbps()
	duration := time.Since(startTime).Seconds()

	// Extract jitter and packet loss from server
	// Always extract values (even if 0) since they represent actual measurements
	jitterMs := milliseconds(targetServer.Jitter)

	// Negative if the test did not measure it
	packetLossPct := targetServer.PacketLoss.LossPercent()

	// Reset DataManager to clear accumulated chunks from upload test
	// This prevents memory accumulation across multiple test runs
	if targetServer.Context != nil && targetServer.Context.Manager != nil {
		targetServer.Context.Reset()
	}

	return &TestResult{
		Backend:         "speedtest",
		ServerID:        targetServer.ID,
		ServerLocation:  targetServer.Name,
		ServerName:      targetServer.Name,
		ServerCountry:   targetServer.Country,
		DownloadMbps:    downloadMbps,
		UploadMbps:      uploadMbps,
		LatencyMs:       latencyMs,
		JitterMs:        jitterMs,
		PacketLossPct:   packetLossPct,
		TestDurationSec: duration,
		Success:         true,
	}, nil
}
