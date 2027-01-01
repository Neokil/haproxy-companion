// Package application contains the use cases: monitoring traffic and changing
// the HAProxy configuration.
package application

import (
	"context"
	"log"
	"sync"
	"time"

	"github.com/Neokil/haproxy-companion/internal/domain/traffic"
)

const sampleInterval = 10 * time.Second

// Sampler reads the current HAProxy counters.
type Sampler interface {
	Sample() (traffic.Snapshot, error)
}

// HistoryRepository persists completed minutes.
type HistoryRepository interface {
	Load(cutoff int64, add func(traffic.Frame)) error
	Append(traffic.Frame) error
	Prune(cutoff int64) error
}

// Monitor collects traffic in the background and reports on it.
type Monitor struct {
	sampler Sampler
	repo    HistoryRepository

	mu         sync.Mutex
	history    *traffic.History
	storageErr string
	lastPrune  int64
}

func NewMonitor(sampler Sampler, repo HistoryRepository, now time.Time) (*Monitor, error) {
	m := &Monitor{sampler: sampler, repo: repo, history: traffic.NewHistory()}
	return m, repo.Load(now.Unix()/60-traffic.Retention, m.history.Restore)
}

// Run samples until ctx is done, then saves the unfinished minute.
func (m *Monitor) Run(ctx context.Context) {
	ticker := time.NewTicker(sampleInterval)
	defer ticker.Stop()
	lastError := ""
	for {
		snap, err := m.sampler.Sample()
		if err != nil && err.Error() != lastError {
			log.Printf("collection failed: %v", err)
			lastError = err.Error()
		} else if err == nil && lastError != "" {
			log.Print("HAProxy collection recovered")
			lastError = ""
		}
		m.record(time.Now(), snap, err)
		select {
		case <-ticker.C:
		case <-ctx.Done():
			m.mu.Lock()
			m.save(m.history.Flush())
			m.mu.Unlock()
			return
		}
	}
}

func (m *Monitor) record(now time.Time, snap traffic.Snapshot, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err != nil {
		m.save(m.history.ObserveFailure(now, err))
	} else {
		m.save(m.history.Observe(now, snap))
	}
	if minute := now.Unix() / 60; minute-m.lastPrune >= 60 || minute < m.lastPrune {
		m.lastPrune = minute
		m.history.Prune(minute - traffic.Retention)
		m.storageFailed(m.repo.Prune(minute - traffic.Retention))
	}
}

func (m *Monitor) save(f *traffic.Frame) {
	if f != nil {
		m.storageFailed(m.repo.Append(*f))
	}
}

func (m *Monitor) storageFailed(err error) {
	if err != nil {
		m.storageErr = err.Error()
		log.Printf("history write failed: %v", err)
	}
}

// Report returns the traffic history for a range such as "7d".
func (m *Monitor) Report(period string, now time.Time) traffic.Report {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.history.Report(period, now)
	r.StorageError = m.storageErr
	return r
}
