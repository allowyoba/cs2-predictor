package app

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

type cpuTicks struct{ total, steal uint64 }

func parseCPUTicks(raw []byte) (cpuTicks, error) {
	fields := strings.Fields(strings.SplitN(string(raw), "\n", 2)[0])
	if len(fields) < 9 || fields[0] != "cpu" {
		return cpuTicks{}, fmt.Errorf("aggregate CPU counters unavailable")
	}
	var ticks cpuTicks
	// Guest counters are already included in user and nice.
	for i, field := range fields[1:9] {
		value, err := strconv.ParseUint(field, 10, 64)
		if err != nil {
			return cpuTicks{}, fmt.Errorf("invalid CPU counter: %w", err)
		}
		ticks.total += value
		if i == 7 {
			ticks.steal = value
		}
	}
	return ticks, nil
}

func (current cpuTicks) stealSince(previous cpuTicks) (float64, error) {
	if current.total <= previous.total || current.steal < previous.steal {
		return 0, fmt.Errorf("CPU counters reset or did not advance")
	}
	total, steal := current.total-previous.total, current.steal-previous.steal
	if steal > total {
		return 0, fmt.Errorf("inconsistent CPU steal counters")
	}
	return float64(steal) / float64(total), nil
}

func readCPUTicks() (cpuTicks, error) {
	raw, err := os.ReadFile("/proc/stat")
	if err != nil {
		return cpuTicks{}, err
	}
	return parseCPUTicks(raw)
}

func sampleCPUSteal(ctx context.Context) (float64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	before, err := readCPUTicks()
	if err != nil {
		return 0, err
	}
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-timer.C:
	}
	after, err := readCPUTicks()
	if err != nil {
		return 0, err
	}
	return after.stealSince(before)
}
