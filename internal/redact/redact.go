package redact

import (
	"bytes"
	"encoding/json"
	"errors"
	"html"
	"regexp"
	"strings"
)

// A cheap necessary condition avoids scanning multi-megabyte logs with
// every regular expression. Apply whole cookies and query parameters first.
var secrets = []struct {
	format  bool
	marker  string
	pattern *regexp.Regexp
}{
	{true, "-----BEGIN", regexp.MustCompile(`-----BEGIN (?:[A-Z0-9]+ )*PRIVATE KEY-----[\s\S]*?(?:-----END (?:[A-Z0-9]+ )*PRIVATE KEY-----|$)`)},
	{false, ":", regexp.MustCompile(`(?i)\b(?:Set-)?Cookie:[^\n]*`)},
	{false, "?&", regexp.MustCompile(`(?i)[?&](?:token|key|api_?key|access_token|auth|signature|sig)=[^\s&"']+`)},
	{true, "gh", regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9_]{20,}\b`)},
	{true, "github_pat_", regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{20,}\b`)},
	{true, "sk-", regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{16,}\b`)},
	{false, "bearer", regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9\-._~+/]{8,}=*`)},
	{false, ":=", regexp.MustCompile(`(?i)\b[A-Za-z_]*KEY[A-Za-z_]*\s*[:=]\s*['"]?[A-Za-z0-9+/_-]{16,}['"]?`)},
	{false, ":=", regexp.MustCompile(`(?i)\b(?:api[_-]?key|secret|token|password|passwd|authorization|bearer)\b["']?\s*[:=]\s*["']?[^\s"',;]+`)},
	{true, "eyJ", regexp.MustCompile(`\beyJ[\w-]{8,}\.[\w-]{8,}\.[\w-]{8,}`)},
	{true, "AKIA", regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`)},
	{true, "xox", regexp.MustCompile(`\bxox[abprs]-[\w-]{8,}`)},
}

// ContainsCredential matches credential formats without treating descriptions
// of authentication headers or configuration fields as credentials.
func ContainsCredential(s string) bool {
	for _, rule := range secrets {
		if rule.format && strings.Contains(s, rule.marker) && rule.pattern.MatchString(s) {
			return true
		}
	}
	return false
}

func Scrub(s string) string {
	for _, rule := range secrets {
		switch rule.marker {
		case ":=", "?&":
			if !strings.ContainsAny(s, rule.marker) {
				continue
			}
		case "bearer":
			if !strings.Contains(strings.ToLower(s), rule.marker) {
				continue
			}
		default:
			if !strings.Contains(s, rule.marker) {
				continue
			}
		}
		s = rule.pattern.ReplaceAllString(s, "[redacted]")
	}
	return s
}

func Untrusted(source, text string) string {
	return `<untrusted_external_text source="` + html.EscapeString(Scrub(source)) + `">` + html.EscapeString(Scrub(text)) + "</untrusted_external_text>"
}

// ScrubJSON matches decoded strings, including escaped whitespace and
// Unicode, then checks the serialized result for key/value pairs. UseNumber preserves
// GitHub's integer IDs, even when they exceed float64's exact range.
func ScrubJSON(raw []byte) (text string, changed bool, err error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return "", false, errors.New("invalid JSON")
	}
	var clean func(any) any
	clean = func(v any) any {
		switch x := v.(type) {
		case string:
			safe := Scrub(x)
			changed = changed || safe != x
			return safe
		case []any:
			for i, item := range x {
				x[i] = clean(item)
			}
		case map[string]any:
			for k, item := range x {
				x[k] = clean(item)
			}
		}
		return v
	}
	var buf strings.Builder
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(clean(value)); err != nil {
		return "", false, errors.New("invalid JSON")
	}
	normalized := strings.TrimSuffix(buf.String(), "\n")
	text = Scrub(normalized)
	return text, changed || text != normalized, nil
}
