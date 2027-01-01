// Package traffic is the domain model for HAProxy traffic history: it turns
// cumulative backend counters into per-minute metrics and reports over them.
package traffic

import (
	"sort"
	"time"
)

const (
	// Retention is how many minutes of history are kept.
	Retention = 31 * 24 * 60
	// maxSampleGap is the longest pause between samples that still counts as
	// continuous; traffic is never attributed across longer gaps.
	maxSampleGap = 30 * time.Second
)

// Stat is the state of one backend at a point in time. In and Out are cumulative.
type Stat struct {
	Sessions uint32
	In, Out  uint64
	Status   string
}

// Snapshot is one sample of all monitored backends of one HAProxy process.
type Snapshot struct {
	PID   string
	Stats map[string]Stat
}

// Metric is the traffic within a time bucket.
type Metric struct {
	Up   uint64 `json:"up"`
	Down uint64 `json:"down"`
	Peak uint32 `json:"peak"`
}

// Add combines two metrics that cover different samples.
func (m Metric) Add(o Metric) Metric {
	return Metric{Up: m.Up + o.Up, Down: m.Down + o.Down, Peak: max(m.Peak, o.Peak)}
}

// Overlay combines two independent recordings of the same samples.
func (m Metric) Overlay(o Metric) Metric {
	return Metric{Up: max(m.Up, o.Up), Down: max(m.Down, o.Down), Peak: max(m.Peak, o.Peak)}
}

// Frame holds the metrics of all backends for one minute (Unix time / 60).
type Frame struct {
	Minute  int64
	Metrics map[string]Metric
}

// ServiceReport is the history of one backend, in equally sized buckets.
type ServiceReport struct {
	Name    string  `json:"name"`
	Status  string  `json:"status"`
	Current *uint32 `json:"current"`
	Metric
	Points []*Metric `json:"points"`
}

// Report is the history of all backends over a time range.
type Report struct {
	Range        string          `json:"range"`
	Start        int64           `json:"start"`
	Step         int64           `json:"step"`
	Count        int             `json:"count"`
	AsOf         int64           `json:"asOf"`
	LastSample   int64           `json:"lastSample"`
	Error        string          `json:"error,omitempty"`
	StorageError string          `json:"storageError,omitempty"`
	Routes       []ServiceReport `json:"routes"`
}

type point struct {
	minute int64
	Metric
}

// History is the aggregate that owns all recorded traffic. It is not safe for
// concurrent use.
type History struct {
	points   map[string][]point
	pending  map[string]Metric
	minute   int64
	previous Snapshot
	current  map[string]Stat
	last     time.Time
	err      string
}

func NewHistory() *History {
	return &History{points: map[string][]point{}, pending: map[string]Metric{}, current: map[string]Stat{}}
}

// Restore adds an already persisted frame.
func (h *History) Restore(f Frame) {
	for name, m := range f.Metrics {
		h.add(name, point{f.Minute, m})
	}
}

func (h *History) add(name string, p point) {
	a := h.points[name]
	i := sort.Search(len(a), func(i int) bool { return a[i].minute >= p.minute })
	if i < len(a) && a[i].minute == p.minute {
		a[i].Metric = a[i].Metric.Add(p.Metric)
		return
	}
	a = append(a, point{})
	copy(a[i+1:], a[i:])
	a[i] = p
	h.points[name] = a
}

// Observe records a sample. When it starts a new minute, the completed one is
// returned so that it can be persisted.
func (h *History) Observe(now time.Time, snap Snapshot) *Frame {
	done := h.advance(now)
	gap := now.Sub(h.last)
	continuous := snap.PID == h.previous.PID && !h.last.IsZero() && gap > 0 && gap <= maxSampleGap
	for name, cur := range snap.Stats {
		m := Metric{Peak: cur.Sessions}
		if prev, ok := h.previous.Stats[name]; continuous && ok {
			if cur.In >= prev.In {
				m.Up = cur.In - prev.In
			}
			if cur.Out >= prev.Out {
				m.Down = cur.Out - prev.Out
			}
		}
		h.pending[name] = h.pending[name].Add(m)
	}
	h.err, h.current, h.previous, h.last = "", snap.Stats, snap, now
	return done
}

// ObserveFailure records that no sample could be taken.
func (h *History) ObserveFailure(now time.Time, err error) *Frame {
	done := h.advance(now)
	h.err = err.Error()
	h.previous = Snapshot{} // never attribute traffic across a failure
	return done
}

func (h *History) advance(now time.Time) *Frame {
	t := now.Unix() / 60
	if h.minute == t {
		return nil
	}
	done := h.Flush()
	h.minute = t
	return done
}

// Flush completes the current minute, returning nil if it has no data.
func (h *History) Flush() *Frame {
	if len(h.pending) == 0 {
		return nil
	}
	f := Frame{h.minute, h.pending}
	h.Restore(f)
	h.pending = map[string]Metric{}
	return &f
}

// Prune drops everything before the given minute.
func (h *History) Prune(cutoff int64) {
	for name, a := range h.points {
		i := sort.Search(len(a), func(i int) bool { return a[i].minute >= cutoff })
		if i == len(a) {
			delete(h.points, name)
		} else if i > 0 {
			h.points[name] = a[:copy(a, a[i:])]
		}
	}
}

func rangeSpec(period string) (name string, minutes, step int64) {
	switch period {
	case "1h":
		return period, 60, 1
	case "1d":
		return period, 1440, 5
	case "30d":
		return period, 43200, 120
	default:
		return "7d", 10080, 30
	}
}

// Report summarises one of the ranges 1h, 1d, 7d (default) or 30d.
func (h *History) Report(period string, now time.Time) Report {
	period, minutes, step := rangeSpec(period)
	end := now.Unix()/60 + 1
	start := end - minutes
	n := int(minutes / step)
	r := Report{Range: period, Start: start * 60, Step: step * 60, Count: n, AsOf: now.Unix(), Error: h.err, Routes: []ServiceReport{}}
	if !h.last.IsZero() {
		r.LastSample = h.last.Unix()
	}
	for _, name := range h.names() {
		x := ServiceReport{Name: name, Status: "Removed", Points: make([]*Metric, n)}
		if cur, ok := h.current[name]; ok {
			if h.err != "" || now.Sub(h.last) > maxSampleGap {
				x.Status = "Stale"
			} else {
				x.Status, x.Current = cur.Status, &cur.Sessions
			}
		}
		hasData := false
		put := func(t int64, m Metric) {
			if t < start || t >= end {
				return
			}
			k := (t - start) / step
			if x.Points[k] == nil {
				x.Points[k] = new(Metric)
			}
			*x.Points[k] = x.Points[k].Add(m)
			x.Metric = x.Metric.Add(m)
			hasData = true
		}
		a := h.points[name]
		for i := sort.Search(len(a), func(i int) bool { return a[i].minute >= start }); i < len(a); i++ {
			put(a[i].minute, a[i].Metric)
		}
		if m, ok := h.pending[name]; ok {
			put(h.minute, m)
		}
		if x.Status != "Removed" || hasData {
			r.Routes = append(r.Routes, x)
		}
	}
	return r
}

func (h *History) names() []string {
	set := map[string]bool{}
	for name := range h.current {
		set[name] = true
	}
	for name := range h.points {
		set[name] = true
	}
	for name := range h.pending {
		set[name] = true
	}
	names := make([]string, 0, len(set))
	for name := range set {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
