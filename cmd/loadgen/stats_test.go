package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestStatsSnapshot(t *testing.T) {
	s := newStats()
	s.observe(200, 10*time.Millisecond, nil)
	s.observe(201, 20*time.Millisecond, nil)
	s.observe(500, 30*time.Millisecond, nil)
	s.observe(0, 40*time.Millisecond, errors.New("connection refused"))
	s.iteration()
	s.iteration()

	got := s.snapshot("read", 2*time.Second)
	want := Report{
		Scenario:        "read",
		DurationSeconds: 2,
		Requests:        4,
		Iterations:      2,
		QPS:             2,
		ErrorRate:       0.5,
		P50MS:           20,
		P95MS:           40,
		P99MS:           40,
		StatusCodes:     map[string]int{"200": 1, "201": 1, "500": 1, "0": 1},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("snapshot = %+v, want %+v", got, want)
	}
}

func TestStatsCountsTransportAndHTTPErrors(t *testing.T) {
	s := newStats()
	s.observe(200, time.Millisecond, nil)
	s.observe(399, time.Millisecond, nil)
	s.observe(400, time.Millisecond, nil)
	s.observe(503, time.Millisecond, nil)
	s.observe(200, time.Millisecond, errors.New("response error"))

	got := s.snapshot("bet", time.Second)
	if got.Requests != 5 {
		t.Fatalf("requests = %d, want 5", got.Requests)
	}
	if got.ErrorRate != 0.6 {
		t.Fatalf("error rate = %v, want 0.6", got.ErrorRate)
	}
	wantCodes := map[string]int{"200": 2, "399": 1, "400": 1, "503": 1}
	if !reflect.DeepEqual(got.StatusCodes, wantCodes) {
		t.Fatalf("status codes = %v, want %v", got.StatusCodes, wantCodes)
	}
}

func TestStatsEmptySnapshot(t *testing.T) {
	got := newStats().snapshot("login", 0)
	if got.Requests != 0 || got.Iterations != 0 || got.QPS != 0 || got.ErrorRate != 0 {
		t.Fatalf("empty snapshot = %+v", got)
	}
	if got.P50MS != 0 || got.P95MS != 0 || got.P99MS != 0 {
		t.Fatalf("empty percentiles = %v/%v/%v", got.P50MS, got.P95MS, got.P99MS)
	}
	if got.StatusCodes == nil || len(got.StatusCodes) != 0 {
		t.Fatalf("status codes = %v, want empty non-nil map", got.StatusCodes)
	}
}

func TestStatsSnapshotDoesNotExposeMutableSamplesOrCounts(t *testing.T) {
	s := newStats()
	s.observe(200, 10*time.Millisecond, nil)
	first := s.snapshot("read", time.Second)
	s.observe(201, 30*time.Millisecond, nil)
	s.iteration()
	first.StatusCodes["200"] = 99
	first.StatusCodes["injected"] = 1

	second := s.snapshot("read", time.Second)
	if second.Requests != 2 || second.Iterations != 1 || second.P50MS != 10 {
		t.Fatalf("second snapshot = %+v", second)
	}
	wantCodes := map[string]int{"200": 1, "201": 1}
	if !reflect.DeepEqual(second.StatusCodes, wantCodes) {
		t.Fatalf("status codes = %v, want %v", second.StatusCodes, wantCodes)
	}
}

func TestStatsConcurrentObservations(t *testing.T) {
	s := newStats()
	const workers = 8
	const perWorker = 100
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < perWorker; j++ {
				s.observe(200, time.Millisecond, nil)
				s.iteration()
			}
		}()
	}
	wg.Wait()

	got := s.snapshot("read", time.Second)
	if got.Requests != workers*perWorker || got.Iterations != workers*perWorker {
		t.Fatalf("requests = %d, iterations = %d", got.Requests, got.Iterations)
	}
	if got.StatusCodes["200"] != workers*perWorker {
		t.Fatalf("200 count = %d", got.StatusCodes["200"])
	}
}

func TestPercentileNearestRank(t *testing.T) {
	samples := []time.Duration{40 * time.Millisecond, 10 * time.Millisecond, 30 * time.Millisecond, 20 * time.Millisecond}
	original := append([]time.Duration(nil), samples...)
	tests := []struct {
		p    float64
		want time.Duration
	}{
		{p: 0, want: 10 * time.Millisecond},
		{p: 25, want: 10 * time.Millisecond},
		{p: 50, want: 20 * time.Millisecond},
		{p: 75, want: 30 * time.Millisecond},
		{p: 95, want: 40 * time.Millisecond},
		{p: 99, want: 40 * time.Millisecond},
		{p: 100, want: 40 * time.Millisecond},
	}
	for _, tt := range tests {
		if got := percentile(samples, tt.p); got != tt.want {
			t.Errorf("percentile(%v) = %v, want %v", tt.p, got, tt.want)
		}
	}
	if !reflect.DeepEqual(samples, original) {
		t.Fatalf("percentile mutated input: %v", samples)
	}
	if got := percentile(nil, 50); got != 0 {
		t.Fatalf("percentile(nil) = %v, want 0", got)
	}
}

func TestWriteReport(t *testing.T) {
	report := Report{
		Scenario:        "read",
		DurationSeconds: 2,
		Requests:        4,
		Iterations:      2,
		QPS:             2,
		ErrorRate:       0.5,
		P50MS:           20,
		P95MS:           40,
		P99MS:           40,
		StatusCodes:     map[string]int{"500": 1, "0": 1, "201": 1, "200": 1},
	}
	var buf bytes.Buffer
	if err := writeReport(&buf, report); err != nil {
		t.Fatalf("writeReport: %v", err)
	}
	output := buf.String()
	want := `{
  "scenario": "read",
  "duration_seconds": 2,
  "requests": 4,
  "iterations": 2,
  "qps": 2,
  "error_rate": 0.5,
  "p50_ms": 20,
  "p95_ms": 40,
  "p99_ms": 40,
  "status_codes": {
    "0": 1,
    "200": 1,
    "201": 1,
    "500": 1
  }
}
`
	if output != want {
		t.Fatalf("JSON output:\n%s\nwant:\n%s", output, want)
	}
	var decoded Report
	if err := json.Unmarshal(buf.Bytes(), &decoded); err != nil {
		t.Fatalf("decode report: %v", err)
	}
	if !strings.HasSuffix(output, "\n") {
		t.Fatal("report does not end with newline")
	}
}

type failingReportWriter struct {
	err error
}

func (w failingReportWriter) Write([]byte) (int, error) {
	return 0, w.err
}

func TestWriteReportPropagatesWriterError(t *testing.T) {
	wantErr := errors.New("write failed")
	if err := writeReport(failingReportWriter{err: wantErr}, Report{}); !errors.Is(err, wantErr) {
		t.Fatalf("writeReport error = %v, want %v", err, wantErr)
	}
}
