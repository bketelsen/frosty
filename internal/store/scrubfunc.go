package store

import (
	"database/sql/driver"

	"modernc.org/sqlite"

	"github.com/bketelsen/frosty/internal/redact"
)

// frosty_scrub(text) applies redact.Scrub inside SQL, so a migration that
// moves stored text into a table agents read can scrub it on the way, as
// agent writes are. Other values pass through unchanged. The driver adds it
// to every connection opened after this package loads.
func init() {
	sqlite.MustRegisterDeterministicScalarFunction("frosty_scrub", 1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		switch v := args[0].(type) {
		case string:
			return redact.Scrub(v), nil
		case []byte:
			return redact.Scrub(string(v)), nil
		default:
			return v, nil
		}
	})
}
