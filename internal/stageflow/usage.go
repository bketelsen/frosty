package stageflow

import (
	"encoding/json"
	"regexp"
	"strings"

	"github.com/bketelsen/frosty/internal/redact"
)

// Usage covers only attempts for which the Host received model telemetry.
type Usage struct {
	AttemptCount     int          `json:"attempt_count"`
	ReportedAttempts int          `json:"reported_attempts"`
	Models           []ModelUsage `json:"models"`
}

type ModelUsage struct {
	Model            string  `json:"model"`
	InputTokens      int     `json:"input_tokens"`
	OutputTokens     int     `json:"output_tokens"`
	CacheReadTokens  int     `json:"cache_read_tokens"`
	CacheWriteTokens int     `json:"cache_write_tokens"`
	CostUSD          float64 `json:"cost_usd"`
}

var modelID = regexp.MustCompile(`^[A-Za-z0-9._:/+-]{1,128}$`)

// DecodeUsage applies the strict wire validation to a stored breakdown.
func DecodeUsage(raw json.RawMessage) *Usage { return decodeUsage(raw) }

// DecodeCost applies the strict wire validation to a stored stage cost.
func DecodeCost(raw json.RawMessage) (float64, bool) {
	var v float64
	if !readNonnegative(raw, &v) {
		return 0, false
	}
	if v == 0 {
		v = 0 // never negative zero
	}
	return v, true
}

// Decode exact wire keys and reject the whole breakdown rather than show
// partial totals when any one model is malformed.
func decodeUsage(raw json.RawMessage) *Usage {
	var fields map[string]json.RawMessage
	var models []map[string]json.RawMessage
	var u Usage
	if raw == nil || json.Unmarshal(raw, &fields) != nil ||
		!readNonnegative(fields["attempt_count"], &u.AttemptCount) ||
		!readNonnegative(fields["reported_attempts"], &u.ReportedAttempts) ||
		u.ReportedAttempts == 0 || u.ReportedAttempts > u.AttemptCount ||
		json.Unmarshal(fields["models"], &models) != nil || len(models) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(models))
	for _, row := range models {
		var m ModelUsage
		if json.Unmarshal(row["model"], &m.Model) != nil || !modelID.MatchString(m.Model) ||
			m.Model == "__proto__" || m.Model == "constructor" || m.Model == "prototype" ||
			seen[m.Model] || redact.Scrub(m.Model) != m.Model ||
			!readNonnegative(row["input_tokens"], &m.InputTokens) ||
			!readNonnegative(row["output_tokens"], &m.OutputTokens) ||
			!readNonnegative(row["cache_read_tokens"], &m.CacheReadTokens) ||
			!readNonnegative(row["cache_write_tokens"], &m.CacheWriteTokens) ||
			!readNonnegative(row["cost_usd"], &m.CostUSD) {
			return nil
		}
		seen[m.Model] = true
		u.Models = append(u.Models, m)
	}
	return &u
}

// JSON rejects non-finite numbers and overflow, but null would silently
// leave a numeric destination at zero, which is itself a valid measurement.
func readNonnegative[T int | float64](raw json.RawMessage, dst *T) bool {
	if len(raw) == 0 || string(raw) == "null" || json.Unmarshal(raw, dst) != nil || *dst < 0 {
		return false
	}
	// A tiny negative cost can round to negative zero. Allow literal zero only.
	if raw[0] == '-' {
		mantissa, _, _ := strings.Cut(strings.ToLower(string(raw)), "e")
		return !strings.ContainsAny(mantissa, "123456789")
	}
	return true
}
