package stats

import (
	"math"
	"testing"
	"time"
)

func near(a, b float64) bool { return math.Abs(a-b) < 0.01 }

func sample(at time.Time, kv map[string]uint64) Sample {
	return Sample{At: at, Values: kv}
}

func TestSummarizeFirstSample(t *testing.T) {
	now := time.Unix(1000, 0)
	s := Summarize(nil, sample(now, map[string]uint64{
		"Uptime": 100, "Questions": 1500, "Slow_queries": 3,
		"Threads_connected": 7, "Threads_running": 2, "Threads_cached": 1,
		"Com_select": 60, "Com_insert": 20, "Com_update": 10, "Com_delete": 10,
		"Key_reads": 10, "Key_read_requests": 1000,
		"Innodb_buffer_pool_reads": 5, "Innodb_buffer_pool_read_requests": 1000,
		"Bytes_received": 2000, "Bytes_sent": 5000,
	}))
	if s.HasNow {
		t.Error("the first sample has no interval, HasNow should be false")
	}
	if s.Uptime != 100*time.Second || s.Questions != 1500 || s.SlowTotal != 3 {
		t.Errorf("totals wrong: %+v", s)
	}
	if !near(s.QPSAvg, 15) {
		t.Errorf("QPSAvg = %v, want 15", s.QPSAvg)
	}
	if s.ThreadsConnected != 7 || s.ThreadsRunning != 2 || s.ThreadsCached != 1 {
		t.Errorf("threads wrong: %+v", s)
	}
	if !near(s.MixTotal.Select, 60) || !near(s.MixTotal.Insert, 20) || !near(s.MixTotal.Update, 10) || !near(s.MixTotal.Delete, 10) {
		t.Errorf("MixTotal = %+v", s.MixTotal)
	}
	if !s.KeyEfficiencyKnown || !near(s.KeyEfficiency, 99) {
		t.Errorf("KeyEfficiency = %v (known %v), want 99", s.KeyEfficiency, s.KeyEfficiencyKnown)
	}
	if !s.BufferPoolHitKnown || !near(s.BufferPoolHit, 99.5) {
		t.Errorf("BufferPoolHit = %v (known %v), want 99.5", s.BufferPoolHit, s.BufferPoolHitKnown)
	}
	if !near(s.BytesInAvg, 20) || !near(s.BytesOutAvg, 50) {
		t.Errorf("bytes avg = %v/%v", s.BytesInAvg, s.BytesOutAvg)
	}
	if s.HasQueryCache {
		t.Error("HasQueryCache should be false when Qcache counters are absent")
	}
}

func TestSummarizeInterval(t *testing.T) {
	t0 := time.Unix(1000, 0)
	prev := sample(t0, map[string]uint64{
		"Uptime": 100, "Questions": 1000, "Slow_queries": 3,
		"Com_select": 100, "Com_insert": 100, "Com_update": 0, "Com_delete": 0,
		"Bytes_received": 1000, "Bytes_sent": 1000,
		"Qcache_hits": 10,
	})
	cur := sample(t0.Add(10*time.Second), map[string]uint64{
		"Uptime": 110, "Questions": 1500, "Slow_queries": 8,
		"Com_select": 130, "Com_insert": 110, "Com_update": 0, "Com_delete": 0,
		"Bytes_received": 3000, "Bytes_sent": 6000,
		"Qcache_hits": 40,
	})
	s := Summarize(&prev, cur)
	if !s.HasNow {
		t.Fatal("HasNow should be true with a previous sample")
	}
	if !near(s.QPSNow, 50) {
		t.Errorf("QPSNow = %v, want 50", s.QPSNow)
	}
	if !near(s.SlowNow, 0.5) {
		t.Errorf("SlowNow = %v, want 0.5", s.SlowNow)
	}
	if !near(s.MixNow.Select, 75) || !near(s.MixNow.Insert, 25) {
		t.Errorf("MixNow = %+v, want 75/25", s.MixNow)
	}
	if !near(s.BytesInNow, 200) || !near(s.BytesOutNow, 500) {
		t.Errorf("bytes now = %v/%v", s.BytesInNow, s.BytesOutNow)
	}
	if !s.HasQueryCache || !near(s.QcacheHitsNow, 3) {
		t.Errorf("query cache: has=%v hits/s=%v, want 3", s.HasQueryCache, s.QcacheHitsNow)
	}
}

func TestSummarizeCounterReset(t *testing.T) {
	t0 := time.Unix(1000, 0)
	prev := sample(t0, map[string]uint64{"Uptime": 5000, "Questions": 90000})
	cur := sample(t0.Add(5*time.Second), map[string]uint64{"Uptime": 3, "Questions": 12})
	s := Summarize(&prev, cur)
	if s.QPSNow != 0 {
		t.Errorf("QPSNow after a counter reset = %v, want 0", s.QPSNow)
	}
}

func TestSummarizeZeroDenominators(t *testing.T) {
	s := Summarize(nil, sample(time.Unix(1, 0), map[string]uint64{}))
	if s.KeyEfficiencyKnown || s.BufferPoolHitKnown {
		t.Error("ratios with no requests should be reported as unknown")
	}
	if s.QPSAvg != 0 || s.MixTotal.Select != 0 {
		t.Errorf("expected zeros, got %+v", s)
	}
}

func TestCommands(t *testing.T) {
	t0 := time.Unix(1000, 0)
	prev := sample(t0, map[string]uint64{"Com_select": 50, "Com_insert": 30, "Questions": 1})
	cur := sample(t0.Add(time.Second), map[string]uint64{
		"Com_select": 80, "Com_insert": 30, "Com_set_option": 20, "Com_delete": 0, "Questions": 99,
	})
	got := Commands(&prev, cur)
	if len(got) != 3 {
		t.Fatalf("got %d commands, want 3 (zero totals and non-Com counters dropped): %+v", len(got), got)
	}
	if got[0].Name != "select" || got[0].Total != 80 || got[0].Delta != 30 {
		t.Errorf("first = %+v", got[0])
	}
	if got[1].Name != "insert" || got[1].Delta != 0 {
		t.Errorf("second = %+v", got[1])
	}
	// Com_set_option was absent from the previous sample, so its delta is unknown and counts as 0.
	if got[2].Name != "set option" || got[2].Total != 20 || got[2].Delta != 0 {
		t.Errorf("third = %+v", got[2])
	}
	if !near(got[0].Pct, 80.0/130.0*100) {
		t.Errorf("Pct = %v", got[0].Pct)
	}
	if !near(got[0].DeltaPct, 100) {
		t.Errorf("DeltaPct = %v, want 100", got[0].DeltaPct)
	}
	if first := Commands(nil, cur); first[0].Delta != 0 {
		t.Errorf("without a previous sample deltas should be 0, got %+v", first[0])
	}
}

func TestHuman(t *testing.T) {
	cases := map[float64]string{
		0:       "0",
		7:       "7",
		999:     "999",
		1000:    "1.0k",
		1536:    "1.5k",
		2500000: "2.5M",
		3.2e9:   "3.2G",
		0.25:    "0.2",
		12.34:   "12",
	}
	for in, want := range cases {
		if got := Human(in); got != want {
			t.Errorf("Human(%v) = %q, want %q", in, got, want)
		}
	}
}

func TestUptime(t *testing.T) {
	d := 3*24*time.Hour + 4*time.Hour + 5*time.Minute + 6*time.Second
	if got := Uptime(d); got != "3+04:05:06" {
		t.Errorf("Uptime = %q", got)
	}
	if got := Uptime(59 * time.Second); got != "0+00:00:59" {
		t.Errorf("Uptime = %q", got)
	}
}
