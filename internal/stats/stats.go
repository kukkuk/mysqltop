// Package stats turns raw status counter samples into rates and ratios.
package stats

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// Sample is one reading of the server's global status counters.
type Sample struct {
	At     time.Time
	Values map[string]uint64
}

// Mix is the share of each statement type, in percent.
type Mix struct {
	Select, Insert, Update, Delete float64
}

// Summary holds the figures shown in the header. The "Avg" figures are since
// server start; the "Now" figures cover the interval since the previous sample.
type Summary struct {
	Uptime    time.Duration
	Questions uint64
	SlowTotal uint64

	HasNow  bool
	QPSAvg  float64
	QPSNow  float64
	SlowNow float64

	ThreadsConnected uint64
	ThreadsRunning   uint64
	ThreadsCached    uint64

	MixTotal Mix
	MixNow   Mix

	KeyEfficiency      float64
	KeyEfficiencyKnown bool
	BufferPoolHit      float64
	BufferPoolHitKnown bool

	BytesInAvg, BytesOutAvg float64
	BytesInNow, BytesOutNow float64

	HasQueryCache bool
	QcacheHitsNow float64
}

// delta returns cur-prev, or 0 if the counter went backwards (server restart
// or FLUSH STATUS).
func delta(prev, cur uint64) uint64 {
	if cur < prev {
		return 0
	}
	return cur - prev
}

func mix(sel, ins, upd, del uint64) Mix {
	total := float64(sel + ins + upd + del)
	if total == 0 {
		return Mix{}
	}
	return Mix{
		Select: float64(sel) / total * 100,
		Insert: float64(ins) / total * 100,
		Update: float64(upd) / total * 100,
		Delete: float64(del) / total * 100,
	}
}

// hitRatio returns 100 - misses/requests as a percentage.
func hitRatio(misses, requests uint64) (float64, bool) {
	if requests == 0 {
		return 0, false
	}
	return 100 - float64(misses)/float64(requests)*100, true
}

// Summarize computes the header figures. prev may be nil for the first sample.
func Summarize(prev *Sample, cur Sample) Summary {
	v := cur.Values
	s := Summary{
		Uptime:           time.Duration(v["Uptime"]) * time.Second,
		Questions:        v["Questions"],
		SlowTotal:        v["Slow_queries"],
		ThreadsConnected: v["Threads_connected"],
		ThreadsRunning:   v["Threads_running"],
		ThreadsCached:    v["Threads_cached"],
		MixTotal:         mix(v["Com_select"], v["Com_insert"], v["Com_update"], v["Com_delete"]),
	}
	if up := float64(v["Uptime"]); up > 0 {
		s.QPSAvg = float64(v["Questions"]) / up
		s.BytesInAvg = float64(v["Bytes_received"]) / up
		s.BytesOutAvg = float64(v["Bytes_sent"]) / up
	}
	s.KeyEfficiency, s.KeyEfficiencyKnown = hitRatio(v["Key_reads"], v["Key_read_requests"])
	s.BufferPoolHit, s.BufferPoolHitKnown = hitRatio(v["Innodb_buffer_pool_reads"], v["Innodb_buffer_pool_read_requests"])
	_, s.HasQueryCache = v["Qcache_hits"]

	if prev == nil {
		return s
	}
	secs := cur.At.Sub(prev.At).Seconds()
	if secs <= 0 {
		return s
	}
	p := prev.Values
	rate := func(name string) float64 { return float64(delta(p[name], v[name])) / secs }
	s.HasNow = true
	s.QPSNow = rate("Questions")
	s.SlowNow = rate("Slow_queries")
	s.BytesInNow = rate("Bytes_received")
	s.BytesOutNow = rate("Bytes_sent")
	s.QcacheHitsNow = rate("Qcache_hits")
	s.MixNow = mix(
		delta(p["Com_select"], v["Com_select"]),
		delta(p["Com_insert"], v["Com_insert"]),
		delta(p["Com_update"], v["Com_update"]),
		delta(p["Com_delete"], v["Com_delete"]),
	)
	return s
}

// CommandStat is one row of the command summary view.
type CommandStat struct {
	Name     string
	Total    uint64
	Pct      float64
	Delta    uint64
	DeltaPct float64
}

// Commands lists the Com_* counters with a non-zero total, largest first.
// Deltas are against prev, and are 0 when prev is nil or lacks the counter.
func Commands(prev *Sample, cur Sample) []CommandStat {
	var out []CommandStat
	var total, deltaTotal uint64
	for name, n := range cur.Values {
		if !strings.HasPrefix(name, "Com_") || n == 0 {
			continue
		}
		c := CommandStat{Name: strings.ReplaceAll(strings.TrimPrefix(name, "Com_"), "_", " "), Total: n}
		if prev != nil {
			if before, ok := prev.Values[name]; ok {
				c.Delta = delta(before, n)
			}
		}
		total += c.Total
		deltaTotal += c.Delta
		out = append(out, c)
	}
	for i := range out {
		out[i].Pct = float64(out[i].Total) / float64(total) * 100
		if deltaTotal > 0 {
			out[i].DeltaPct = float64(out[i].Delta) / float64(deltaTotal) * 100
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Total != out[j].Total {
			return out[i].Total > out[j].Total
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// Human formats a number compactly: 950, 1.5k, 2.5M, 3.2G.
func Human(n float64) string {
	units := []struct {
		limit  float64
		suffix string
	}{{1e12, "T"}, {1e9, "G"}, {1e6, "M"}, {1e3, "k"}}
	for _, u := range units {
		if n >= u.limit {
			return fmt.Sprintf("%.1f%s", n/u.limit, u.suffix)
		}
	}
	if n >= 10 || n == float64(int64(n)) {
		return fmt.Sprintf("%.0f", n)
	}
	return fmt.Sprintf("%.1f", n)
}

// Uptime formats a duration as days+HH:MM:SS, as the original mytop did.
func Uptime(d time.Duration) string {
	secs := int64(d.Seconds())
	return fmt.Sprintf("%d+%02d:%02d:%02d", secs/86400, secs%86400/3600, secs%3600/60, secs%60)
}
