package web

import (
	"encoding/json"
	"fmt"
)

// payload builds the JSON body text for a data-payload attribute from
// alternating string keys and values. Templates must use it rather than
// assembling JSON by hand.
func payload(pairs ...any) (string, error) {
	if len(pairs)%2 != 0 {
		return "", fmt.Errorf("payload: odd number of arguments")
	}
	m := make(map[string]any, len(pairs)/2)
	for i := 0; i < len(pairs); i += 2 {
		k, ok := pairs[i].(string)
		if !ok {
			return "", fmt.Errorf("payload: key %v is not a string", pairs[i])
		}
		m[k] = pairs[i+1]
	}
	b, err := json.Marshal(m)
	return string(b), err
}
