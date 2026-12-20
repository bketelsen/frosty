package main

import (
	"errors"
	"fmt"

	"tailscale.com/ipn/ipnstate"
)

// requireTagged refuses to serve from a node that carries a person's identity.
// Frosty's nodes must be tagged (design §7.2): an untagged node owned by the
// owner would pass the dashboard's identity check as the owner, so a compromise
// of the internet-facing receiver could act as them.
func requireTagged(st *ipnstate.Status) error {
	if st == nil || st.Self == nil {
		return errors.New("tsnet node is untagged or its status is unavailable; use a tagged auth key")
	}
	if st.Self.Tags != nil && st.Self.Tags.Len() > 0 {
		return nil
	}
	owner := "a user"
	if profile, ok := st.User[st.Self.UserID]; ok && profile.LoginName != "" {
		owner = profile.LoginName
	}
	return fmt.Errorf("tsnet node %q joined untagged, owned by %s; tag it in the Tailscale admin console (for example tag:frosty or tag:frosty-hooks) or rejoin with a tagged auth key", st.Self.HostName, owner)
}
