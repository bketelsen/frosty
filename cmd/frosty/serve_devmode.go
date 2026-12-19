//go:build devmode

package main

import (
	"errors"
	"flag"
	"log/slog"
	"net"

	"github.com/bketelsen/frosty/internal/config"
	"github.com/bketelsen/frosty/internal/tsauth"
)

type devOptions struct{ addr string }

func (d *devOptions) addFlags(fs *flag.FlagSet) {
	fs.Func("dev-listen", "serve HTTP on a loopback host:port without Tailscale", func(addr string) error {
		host, port, err := net.SplitHostPort(addr)
		if err != nil || port == "" {
			return errors.New("expected loopback host:port")
		}
		switch host {
		case "localhost":
			// Avoid hostname resolution changing the bind address.
			host = "127.0.0.1"
		case "127.0.0.1", "::1":
		default:
			return errors.New("only loopback addresses are allowed")
		}
		d.addr = net.JoinHostPort(host, port)
		return nil
	})
}

func (d devOptions) listen(cfg *config.Config, log *slog.Logger) (net.Listener, tsauth.WhoIser, error) {
	if d.addr == "" {
		return nil, nil, nil
	}
	ln, err := net.Listen("tcp", d.addr)
	if err != nil {
		return nil, nil, err
	}
	log.Warn("devmode uses a fixed owner identity without Tailscale", "address", ln.Addr())
	return ln, tsauth.Static{ID: tsauth.Identity{Login: cfg.OwnerLogin, Node: "devmode"}}, nil
}
