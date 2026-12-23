package redact

import (
	"bytes"
	"encoding/json"
	"errors"
	"html"
	"io"
	"regexp"
	"strconv"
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
	{true, "frd_", regexp.MustCompile(`frd_[A-Za-z0-9_-]{20,}`)},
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

// ScrubValues scrubs each string value in a JSON document and re-encodes it
// token by token, keeping keys and their order. It makes no pass over the
// serialized text. Use it for Frosty's own records, whose keys are fixed: a
// pass over serialized JSON can cut it short (some patterns run to the end of
// the line) or eat the backslash of an escaped quote. External JSON, where a
// key can name a secret, goes through ScrubJSON.
func ScrubValues(raw []byte) (string, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	type frame struct {
		object bool
		items  int // values in an array; keys and values in an object
	}
	var stack []frame
	var buf strings.Builder
	// next writes the separator before a key or value and reports whether
	// the token is an object key.
	next := func() bool {
		if len(stack) == 0 {
			return false
		}
		f := &stack[len(stack)-1]
		key := f.object && f.items%2 == 0
		switch {
		case f.object && !key:
			buf.WriteByte(':')
		case f.items > 0:
			buf.WriteByte(',')
		}
		f.items++
		return key
	}
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", errors.New("invalid JSON")
		}
		switch t := tok.(type) {
		case json.Delim:
			if t == '{' || t == '[' {
				next()
				stack = append(stack, frame{object: t == '{'})
			} else {
				stack = stack[:len(stack)-1]
			}
			buf.WriteByte(byte(t))
		case string:
			if !next() {
				t = Scrub(t)
			}
			data, err := json.Marshal(t)
			if err != nil {
				return "", err
			}
			buf.Write(data)
		case json.Number:
			next()
			buf.WriteString(t.String())
		case bool:
			next()
			buf.WriteString(strconv.FormatBool(t))
		case nil:
			next()
			buf.WriteString("null")
		}
		if len(stack) == 0 {
			break // one complete value; anything after it is refused below
		}
	}
	if len(stack) != 0 || buf.Len() == 0 {
		return "", errors.New("invalid JSON")
	}
	if _, err := dec.Token(); err != io.EOF {
		return "", errors.New("invalid JSON: more than one value")
	}
	return buf.String(), nil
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
