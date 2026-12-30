package app

import (
	"context"
	"encoding/json"
	"errors"
	"runtime"
	"testing"

	"cybersport-predictor/internal/platform/common"
)

func TestCPUStealUsesIntervalAndExcludesGuestCounters(t *testing.T) {
	before, err := parseCPUTicks([]byte("cpu  100 20 30 400 5 6 7 10 90 8\ncpu0 0\n"))
	if err != nil {
		t.Fatal(err)
	}
	after, err := parseCPUTicks([]byte("cpu  110 20 30 400 5 6 7 100 100 8\n"))
	if err != nil {
		t.Fatal(err)
	}
	steal, err := after.stealSince(before)
	if err != nil || steal != 0.9 {
		t.Fatalf("steal=%v err=%v", steal, err)
	}
}
func TestCPUStealRejectsUnavailableAndResetCounters(t *testing.T) {
	for _, raw := range []string{"", "cpu 1 2 3", "cpu0 1 2 3 4 5 6 7 8", "cpu 1 2 3 4 5 6 7 bad"} {
		if _, err := parseCPUTicks([]byte(raw)); err == nil {
			t.Fatalf("accepted %q", raw)
		}
	}
	for _, after := range []cpuTicks{{total: 100, steal: 10}, {total: 99, steal: 10}, {total: 110, steal: 9}, {total: 110, steal: 30}} {
		if _, err := after.stealSince(cpuTicks{total: 100, steal: 10}); err == nil {
			t.Fatalf("accepted %+v", after)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := sampleCPUSteal(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation=%v", err)
	}
}
func TestHostPressureIncludesOnlyMeasuredHighLoadSteal(t *testing.T) {
	for _, tc := range []struct {
		name, resource string
		steal          []float64
		want           float64
	}{
		{name: "high steal", resource: "load", steal: []float64{0.89}, want: 89},
		{name: "low steal", resource: "load", steal: []float64{0.01}},
		{name: "unavailable", resource: "load"},
		{name: "invalid", resource: "load", steal: []float64{2}},
		{name: "different resource", resource: "disk", steal: []float64{0.9}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			monitor, _ := newHostMonitor(t)
			outbox := &fakeSettlementOutbox{}
			monitor.Alerter.Outbox = outbox
			monitor.evaluate(context.Background(), tc.resource, 5, 4, tc.steal...)
			monitor.evaluate(context.Background(), tc.resource, 6, 4, tc.steal...)
			if len(outbox.payloads) != 1 {
				t.Fatalf("messages=%d", len(outbox.payloads))
			}
			var n common.AdminAlertNotification
			if err := json.Unmarshal([]byte(outbox.payloads[0]), &n); err != nil {
				t.Fatal(err)
			}
			if n.CPUStealPercent != tc.want {
				t.Fatalf("steal=%v want=%v", n.CPUStealPercent, tc.want)
			}
		})
	}
}

func TestSampleCPUStealReadsLinuxCounters(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux /proc/stat")
	}
	steal, err := sampleCPUSteal(context.Background())
	if err != nil || steal < 0 || steal > 1 {
		t.Fatalf("steal=%v err=%v", steal, err)
	}
}
