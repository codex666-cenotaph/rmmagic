package store

import (
	"testing"
	"time"
)

func TestBucketFleetMinutes(t *testing.T) {
	since := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	m := func(min int, cpu float64, n int, mem float64, memN, devices int) FleetMinute {
		return FleetMinute{Minute: since.Add(time.Duration(min) * time.Minute), CPUSum: cpu, N: n, MemSum: mem, MemN: memN, Devices: devices}
	}
	got := BucketFleetMinutes([]FleetMinute{
		m(-1, 999, 1, 0, 0, 1), // before the range: ignored
		m(0, 100, 2, 80, 2, 2), // bucket 0 (5-minute buckets)
		m(1, 60, 2, 0, 0, 2),
		m(4, 30, 1, 10, 1, 1),
		m(10, 50, 1, 0, 0, 3), // bucket 2
	}, since, 5*time.Minute)
	if len(got) != 2 || got[0].Index != 0 || got[1].Index != 2 {
		t.Fatalf("buckets %+v", got)
	}
	// Sample-weighted means, as FleetSeries: (100+60+30)/5 and (80+10)/3.
	if got[0].CPU != 38 || got[0].Mem == nil || *got[0].Mem != 30 || got[0].Reporting != 2 {
		t.Fatalf("bucket 0 %+v mem %v", got[0], *got[0].Mem)
	}
	if got[1].Mem != nil || got[1].Reporting != 3 {
		t.Fatalf("bucket 2 %+v", got[1])
	}
}
