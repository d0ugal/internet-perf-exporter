package collectors

import (
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"internet-perf-exporter/internal/metrics"
)

// recordFailure marks the backend's last server as failed, or records a failure
// without server labels if it has never succeeded.
func recordFailure(m *metrics.InternetRegistry, backend string) {
	labels := prometheus.Labels{"backend": backend, "server_id": "", "server_location": ""}

	ch := make(chan prometheus.Metric)

	go func() {
		m.TestSuccess.Collect(ch)
		close(ch)
	}()

	for metric := range ch {
		var out dto.Metric
		if metric.Write(&out) != nil {
			continue
		}

		got := prometheus.Labels{}
		for _, pair := range out.GetLabel() {
			got[pair.GetName()] = pair.GetValue()
		}

		if got["backend"] == backend {
			labels = got
		}
	}

	m.TestSuccess.With(labels).Set(0)
}

// dropOtherServers removes a backend's gauges for servers it no longer uses.
func dropOtherServers(m *metrics.InternetRegistry, labels prometheus.Labels) {
	backend := prometheus.Labels{"backend": labels["backend"]}

	for _, vec := range []*prometheus.GaugeVec{
		m.DownloadSpeedMbps, m.UploadSpeedMbps, m.JitterMs, m.PacketLossPct, m.TestSuccess, m.ServerInfo,
	} {
		vec.DeletePartialMatch(backend)
	}
}
