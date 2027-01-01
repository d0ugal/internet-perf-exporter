package collectors

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/showwin/speedtest-go/speedtest"
	"internet-perf-exporter/internal/config"
)

// The list only has nearby servers. One that was asked for by id must be looked
// up, and never replaced by another without a word.
func TestSelectServer(t *testing.T) {
	servers := speedtest.Servers{
		{ID: "1", Name: "Near", Country: "A"},
		{ID: "2", Name: "Next", Country: "B"},
	}
	errMissing := errors.New("missing")

	for name, tc := range map[string]struct {
		cfg     *config.SpeedtestConfig
		want    string
		wantErr bool
	}{
		"closest":          {nil, "1", false},
		"id in the list":   {&config.SpeedtestConfig{ServerID: 2}, "2", false},
		"id far away":      {&config.SpeedtestConfig{ServerID: 99}, "99", false},
		"id unknown":       {&config.SpeedtestConfig{ServerID: 404}, "", true},
		"name":             {&config.SpeedtestConfig{ServerName: "Next"}, "2", false},
		"country":          {&config.SpeedtestConfig{ServerCountry: "B"}, "2", false},
		"name, no country": {&config.SpeedtestConfig{ServerName: "Other", ServerCountry: "B"}, "1", false},
	} {
		got, err := selectServer(servers, tc.cfg, func(id string) (*speedtest.Server, error) {
			if id != "99" {
				return nil, errMissing
			}

			return &speedtest.Server{ID: id}, nil
		})

		if tc.wantErr != (err != nil) {
			t.Errorf("%s: error = %v, want an error: %t", name, err, tc.wantErr)
			continue
		}

		if err == nil && got.ID != tc.want {
			t.Errorf("%s: server = %s, want %s", name, got.ID, tc.want)
		}
	}
}

// Jitter on a wired connection is well below a millisecond.
func TestMillisecondsKeepsFraction(t *testing.T) {
	if got := milliseconds(350 * time.Microsecond); got != 0.35 {
		t.Errorf("milliseconds = %v, want 0.35", got)
	}
}

// The speedtest library reports -1 when packet loss was not measured.
func TestUnmeasuredPacketLossIsAbsent(t *testing.T) {
	r := result("1")
	r.PacketLossPct = -1

	sc := testCollector(&fakeBackend{result: r})
	sc.collect(context.Background(), config.BackendConfig{})

	if got := testutil.CollectAndCount(sc.metrics.PacketLossPct); got != 0 {
		t.Errorf("packet loss series = %d, want 0", got)
	}

	r.PacketLossPct = 0

	sc.collect(context.Background(), config.BackendConfig{})

	if got := testutil.CollectAndCount(sc.metrics.PacketLossPct); got != 1 {
		t.Errorf("packet loss series = %d, want 1 when it was measured as 0", got)
	}
}
