//go:build !devmode

package main

import (
	"flag"
	"log/slog"
	"net"

	"github.com/bketelsen/frosty/internal/config"
	"github.com/bketelsen/frosty/internal/tsauth"
)

type devOptions struct{}

func (*devOptions) addFlags(*flag.FlagSet) {}
func (devOptions) listen(*config.Config, *slog.Logger) (net.Listener, tsauth.WhoIser, error) {
	return nil, nil, nil
}
