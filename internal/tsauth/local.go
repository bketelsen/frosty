package tsauth

import (
	"context"
	"errors"

	"tailscale.com/client/local"
)

type LocalClient struct{ C *local.Client }

func (l LocalClient) WhoIs(ctx context.Context, remoteAddr string) (Identity, error) {
	resp, err := l.C.WhoIs(ctx, remoteAddr)
	if err != nil {
		if errors.Is(err, local.ErrPeerNotFound) {
			return Identity{}, local.ErrPeerNotFound
		}
		// LocalAPI error bodies are not safe to include in request logs.
		return Identity{}, errors.New("local identity lookup failed")
	}
	if resp == nil || resp.Node == nil || resp.UserProfile == nil {
		return Identity{}, errors.New("incomplete identity response")
	}
	return Identity{Login: resp.UserProfile.LoginName, Node: resp.Node.ComputedName, Tags: resp.Node.Tags}, nil
}
