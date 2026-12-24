package proc

import "testing"

func threads() []Thread {
	return []Thread{
		{ID: 1, User: "app", Host: "web-1:5001", DB: "shop", Command: "Query", Time: 12, Info: "SELECT 1"},
		{ID: 2, User: "app", Host: "web-2:5002", DB: "shop", Command: "Sleep", Time: 300},
		{ID: 3, User: "report", Host: "bi-1:6000", DB: "warehouse", Command: "Query", Time: 90},
		{ID: 4, User: "repl", Host: "db-2:7000", Command: "Binlog Dump", Time: 9000},
		{ID: 5, User: "event_scheduler", Host: "localhost", Command: "Daemon", Time: 9000},
	}
}

func ids(ts []Thread) []uint64 {
	out := make([]uint64, len(ts))
	for i, t := range ts {
		out[i] = t.ID
	}
	return out
}

func equal(a, b []uint64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestIsIdle(t *testing.T) {
	for _, th := range threads() {
		want := th.Command != "Query"
		if got := th.IsIdle(); got != want {
			t.Errorf("thread %d (%s) IsIdle = %v, want %v", th.ID, th.Command, got, want)
		}
	}
}

func TestFilter(t *testing.T) {
	cases := []struct {
		name string
		f    Filter
		want []uint64
	}{
		{"none", Filter{}, []uint64{1, 2, 3, 4, 5}},
		{"hide idle", Filter{HideIdle: true}, []uint64{1, 3}},
		{"user substring, case-insensitive", Filter{User: "APP"}, []uint64{1, 2}},
		{"db", Filter{DB: "ware"}, []uint64{3}},
		{"host", Filter{Host: "web-2"}, []uint64{2}},
		{"combined", Filter{User: "app", HideIdle: true}, []uint64{1}},
		{"no match", Filter{User: "nobody"}, []uint64{}},
	}
	for _, c := range cases {
		got := ids(c.f.Apply(threads()))
		if !equal(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestFilterDoesNotModifyInput(t *testing.T) {
	in := threads()
	Filter{HideIdle: true}.Apply(in)
	if !equal(ids(in), []uint64{1, 2, 3, 4, 5}) {
		t.Errorf("input was modified: %v", ids(in))
	}
}

func TestFilterActive(t *testing.T) {
	if (Filter{HideIdle: true}).Active() {
		t.Error("HideIdle alone is not a text filter")
	}
	if !(Filter{DB: "x"}).Active() {
		t.Error("a db filter should count as active")
	}
}

func TestSort(t *testing.T) {
	cases := []struct {
		name    string
		key     SortKey
		reverse bool
		want    []uint64
	}{
		{"time, longest first, ties by id", SortTime, false, []uint64{4, 5, 2, 3, 1}},
		{"time reversed", SortTime, true, []uint64{1, 3, 2, 4, 5}},
		{"id", SortID, false, []uint64{1, 2, 3, 4, 5}},
		{"id reversed", SortID, true, []uint64{5, 4, 3, 2, 1}},
		{"user", SortUser, false, []uint64{1, 2, 5, 4, 3}},
		{"host", SortHost, false, []uint64{3, 4, 5, 1, 2}},
		{"db", SortDB, false, []uint64{4, 5, 1, 2, 3}},
	}
	for _, c := range cases {
		ts := threads()
		Sort(ts, c.key, c.reverse)
		if got := ids(ts); !equal(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestSortKeyNextCycles(t *testing.T) {
	k := SortTime
	seen := map[SortKey]bool{}
	for i := 0; i < 5; i++ {
		seen[k] = true
		if k.String() == "" {
			t.Errorf("sort key %d has no name", k)
		}
		k = k.Next()
	}
	if len(seen) != 5 || k != SortTime {
		t.Errorf("Next should cycle through 5 keys back to the start, saw %d", len(seen))
	}
}
