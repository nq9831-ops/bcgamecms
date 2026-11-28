package recon

import (
	"bytes"
	"crypto/sha256"
	"encoding/csv"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const maxCSVSize = 1 << 20

var csvColumns = []string{
	"channel_order_id",
	"merchant_order_id",
	"amount_minor",
	"currency",
	"status",
	"occurred_at",
	"direction",
}

type channelRow struct {
	channelOrderID string
	merchantOrder  string
	amountMinor    int64
	currency       string
	occurredAt     time.Time
}

type parsedCSV struct {
	rows       []channelRow
	hash       string
	totalMinor int64
}

func parseCSV(data []byte) (parsedCSV, error) {
	if len(data) > maxCSVSize {
		return parsedCSV{}, fmt.Errorf("recon: CSV exceeds %d bytes", maxCSVSize)
	}
	if !utf8.Valid(data) {
		return parsedCSV{}, fmt.Errorf("recon: CSV must be valid UTF-8")
	}
	r := csv.NewReader(bytes.NewReader(data))
	r.FieldsPerRecord = len(csvColumns)
	header, err := r.Read()
	if err != nil {
		return parsedCSV{}, fmt.Errorf("recon: read CSV header: %w", err)
	}
	if len(header) != len(csvColumns) {
		return parsedCSV{}, fmt.Errorf("recon: CSV header must have exactly %d columns", len(csvColumns))
	}
	for i, column := range csvColumns {
		if header[i] != column {
			return parsedCSV{}, fmt.Errorf("recon: CSV column %d must be %q, got %q", i+1, column, header[i])
		}
	}

	var parsed parsedCSV
	seen := make(map[string]struct{})
	for {
		record, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return parsedCSV{}, fmt.Errorf("recon: read CSV row: %w", err)
		}
		if strings.TrimSpace(record[0]) == "" {
			return parsedCSV{}, fmt.Errorf("recon: CSV channel_order_id is required")
		}
		if _, exists := seen[record[0]]; exists {
			return parsedCSV{}, fmt.Errorf("recon: duplicate channel_order_id %q", record[0])
		}
		seen[record[0]] = struct{}{}

		amount, err := strconv.ParseInt(record[2], 10, 64)
		if err != nil || amount <= 0 {
			return parsedCSV{}, fmt.Errorf("recon: amount_minor must be a positive integer, got %q", record[2])
		}
		if strings.TrimSpace(record[3]) == "" {
			return parsedCSV{}, fmt.Errorf("recon: currency is required")
		}
		if !strings.EqualFold(record[4], "SUCCESS") {
			return parsedCSV{}, fmt.Errorf("recon: unsupported channel status %q", record[4])
		}
		occurredAt, err := time.Parse(time.RFC3339, record[5])
		if err != nil {
			return parsedCSV{}, fmt.Errorf("recon: occurred_at must be RFC3339: %w", err)
		}
		if record[6] != "in" {
			return parsedCSV{}, fmt.Errorf("recon: direction must be in, got %q", record[6])
		}
		if amount > math.MaxInt64-parsed.totalMinor {
			return parsedCSV{}, fmt.Errorf("recon: CSV total_minor overflows int64")
		}
		parsed.totalMinor += amount
		parsed.rows = append(parsed.rows, channelRow{
			channelOrderID: record[0],
			merchantOrder:  record[1],
			amountMinor:    amount,
			currency:       record[3],
			occurredAt:     occurredAt,
		})
	}
	parsed.hash = fmt.Sprintf("%x", sha256.Sum256(data))
	return parsed, nil
}
