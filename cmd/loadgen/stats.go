package main

import (
	"encoding/json"
	"io"
	"math"
	"sort"
	"strconv"
	"sync"
	"time"
)

type Report struct {
	Scenario        string         `json:"scenario"`
	DurationSeconds float64        `json:"duration_seconds"`
	Requests        int64          `json:"requests"`
	Iterations      int64          `json:"iterations"`
	QPS             float64        `json:"qps"`
	ErrorRate       float64        `json:"error_rate"`
	P50MS           float64        `json:"p50_ms"`
	P95MS           float64        `json:"p95_ms"`
	P99MS           float64        `json:"p99_ms"`
	StatusCodes     map[string]int `json:"status_codes"`
}

type Stats struct {
	mu          sync.Mutex
	samples     []time.Duration
	statusCodes map[string]int
	requests    int64
	iterations  int64
	errors      int64
}

func newStats() *Stats {
	return &Stats{statusCodes: make(map[string]int)}
}

func (s *Stats) observe(status int, latency time.Duration, requestErr error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests++
	s.samples = append(s.samples, latency)
	s.statusCodes[strconv.Itoa(status)]++
	if requestErr != nil || status >= 400 {
		s.errors++
	}
}

func (s *Stats) iteration() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.iterations++
}

func (s *Stats) snapshot(scenario string, elapsed time.Duration) Report {
	s.mu.Lock()
	samples := append([]time.Duration(nil), s.samples...)
	statusCodes := make(map[string]int, len(s.statusCodes))
	for status, count := range s.statusCodes {
		statusCodes[status] = count
	}
	requests, iterations, errorCount := s.requests, s.iterations, s.errors
	s.mu.Unlock()

	report := Report{
		Scenario:        scenario,
		DurationSeconds: elapsed.Seconds(),
		Requests:        requests,
		Iterations:      iterations,
		StatusCodes:     statusCodes,
	}
	if elapsed > 0 {
		report.QPS = float64(requests) / elapsed.Seconds()
	}
	if requests > 0 {
		report.ErrorRate = float64(errorCount) / float64(requests)
	}
	report.P50MS = milliseconds(percentile(samples, 50))
	report.P95MS = milliseconds(percentile(samples, 95))
	report.P99MS = milliseconds(percentile(samples, 99))
	return report
}

func writeReport(w io.Writer, report Report) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(report)
}

func percentile(samples []time.Duration, p float64) time.Duration {
	if len(samples) == 0 {
		return 0
	}
	sorted := append([]time.Duration(nil), samples...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	if p <= 0 {
		return sorted[0]
	}
	if p >= 100 {
		return sorted[len(sorted)-1]
	}
	rank := int(math.Ceil(p/100*float64(len(sorted)))) - 1
	if rank < 0 {
		rank = 0
	}
	if rank >= len(sorted) {
		rank = len(sorted) - 1
	}
	return sorted[rank]
}

func milliseconds(d time.Duration) float64 {
	return float64(d) / float64(time.Millisecond)
}
