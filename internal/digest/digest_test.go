package digest

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCanonicalSortsKeys(t *testing.T) {
	v := struct {
		Z json.Number
		A []any
	}{json.Number("9007199254740993"), []any{map[string]int{"z": 1, "a": 2}}}
	got, err := Canonical(v)
	if err != nil || string(got) != `{"A":[{"a":2,"z":1}],"Z":9007199254740993}` {
		t.Fatalf("canonical = %s, %v", got, err)
	}
	if _, err := Canonical(make(chan int)); err == nil {
		t.Error("unsupported value accepted")
	}
}

func TestDigestStable(t *testing.T) {
	a := map[string]any{"name": "hello", "budget": 4}
	b := map[string]any{"budget": 4}
	b["name"] = "hello"
	first, err := Of(a)
	if err != nil {
		t.Fatal(err)
	}
	second, err := Of(b)
	if err != nil || first != second || len(first) != 64 || strings.ToLower(first) != first {
		t.Fatalf("digests %q, %q, %v", first, second, err)
	}
}
