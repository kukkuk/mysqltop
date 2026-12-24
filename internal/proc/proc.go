// Package proc filters and sorts the server's thread list.
package proc

import (
	"sort"
	"strings"
)

// Thread is one row of the server's process list.
type Thread struct {
	ID      uint64
	User    string
	Host    string
	DB      string
	Command string
	Time    int64 // seconds in the current state
	State   string
	Info    string // statement text, possibly truncated
}

// IsIdle reports whether the thread is doing no client work: sleeping
// connections, replication dump threads and server daemons.
func (t Thread) IsIdle() bool {
	switch t.Command {
	case "Sleep", "Daemon", "Binlog Dump", "Binlog Dump GTID":
		return true
	}
	return false
}

// Filter selects threads. Text fields match as case-insensitive substrings;
// an empty field matches everything.
type Filter struct {
	User     string
	DB       string
	Host     string
	HideIdle bool
}

// Active reports whether any text filter is set.
func (f Filter) Active() bool {
	return f.User != "" || f.DB != "" || f.Host != ""
}

func contains(value, want string) bool {
	return want == "" || strings.Contains(strings.ToLower(value), strings.ToLower(want))
}

// Apply returns the threads that pass the filter, leaving the input untouched.
func (f Filter) Apply(threads []Thread) []Thread {
	out := make([]Thread, 0, len(threads))
	for _, t := range threads {
		if f.HideIdle && t.IsIdle() {
			continue
		}
		if contains(t.User, f.User) && contains(t.DB, f.DB) && contains(t.Host, f.Host) {
			out = append(out, t)
		}
	}
	return out
}

// SortKey is the column the thread list is ordered by.
type SortKey int

const (
	SortTime SortKey = iota
	SortID
	SortUser
	SortHost
	SortDB
	sortKeyCount
)

func (k SortKey) String() string {
	switch k {
	case SortTime:
		return "time"
	case SortID:
		return "id"
	case SortUser:
		return "user"
	case SortHost:
		return "host"
	case SortDB:
		return "db"
	}
	return ""
}

// Next returns the following sort key, wrapping around.
func (k SortKey) Next() SortKey {
	return (k + 1) % sortKeyCount
}

// Sort orders threads in place. The natural order is longest-running first
// for time and ascending for everything else; reverse flips it. Ties are
// always broken by ascending ID so rows do not jump around between refreshes.
func Sort(threads []Thread, key SortKey, reverse bool) {
	cmp := func(a, b Thread) int {
		switch key {
		case SortTime:
			return compare(b.Time, a.Time)
		case SortID:
			return compare(a.ID, b.ID)
		case SortUser:
			return strings.Compare(a.User, b.User)
		case SortHost:
			return strings.Compare(a.Host, b.Host)
		case SortDB:
			return strings.Compare(a.DB, b.DB)
		}
		return 0
	}
	sort.SliceStable(threads, func(i, j int) bool {
		c := cmp(threads[i], threads[j])
		if reverse {
			c = -c
		}
		if c != 0 {
			return c < 0
		}
		return threads[i].ID < threads[j].ID
	})
}

func compare[T int64 | uint64](a, b T) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}
