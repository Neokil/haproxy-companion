package traffic

import (
	"errors"
	"testing"
	"time"
)

var start = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func snap(pid string, s Stat) Snapshot { return Snapshot{pid, map[string]Stat{"web": s}} }

func TestTrafficIsOnlyCountedWhileContinuous(t *testing.T) {
	h := NewHistory()
	at := func(s int) time.Time { return start.Add(time.Duration(s) * time.Second) }
	h.Observe(at(0), snap("1", Stat{2, 100, 200, "UP"}))
	h.Observe(at(10), snap("1", Stat{5, 120, 400, "UP"}))
	h.Observe(at(20), snap("2", Stat{1, 9000, 9000, "UP"})) // HAProxy restarted
	h.Observe(at(30), snap("2", Stat{1, 5, 10, "UP"}))      // counters reset
	h.ObserveFailure(at(40), errors.New("down"))
	if r := h.Report("1h", at(40)); r.Error != "down" || r.Routes[0].Status != "Stale" || r.Routes[0].Current != nil {
		t.Errorf("failure: %+v", r)
	}
	h.Observe(at(50), snap("2", Stat{1, 7000, 7000, "UP"}))
	done := h.Observe(at(60), snap("2", Stat{3, 7001, 7002, "UP"}))
	if done == nil || done.Minute != start.Unix()/60 || done.Metrics["web"] != (Metric{20, 200, 5}) {
		t.Fatalf("completed minute: %+v", done)
	}
	r := h.Report("1h", at(60))
	if web := r.Routes[0]; r.Count != 60 || web.Metric != (Metric{21, 202, 5}) || *web.Current != 3 || web.Status != "UP" {
		t.Errorf("report: %+v", r)
	}
}

func TestRestoredHistoryExpires(t *testing.T) {
	h := NewHistory()
	minute := start.Unix() / 60
	for _, m := range []int64{minute, minute - 2, minute} { // out of order and repeated
		h.Restore(Frame{m, map[string]Metric{"web": {1, 2, 3}}})
	}
	if r := h.Report("1h", start); len(r.Routes) != 1 || r.Routes[0].Status != "Removed" || r.Routes[0].Metric != (Metric{3, 6, 3}) {
		t.Errorf("%+v", r.Routes)
	}
	if r := h.Report("1h", start.Add(2*time.Hour)); len(r.Routes) != 0 {
		t.Error("data outside of the range")
	}
	h.Prune(minute)
	if r := h.Report("7d", start); r.Routes[0].Up != 2 {
		t.Errorf("after prune: %+v", r.Routes)
	}
}
