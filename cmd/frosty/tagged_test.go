package main

import (
	"strings"
	"testing"

	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tailcfg"
	"tailscale.com/types/views"
)

func TestRequireTaggedNode(t *testing.T) {
	tags := views.SliceOf([]string{"tag:frosty"})
	empty := views.SliceOf([]string{})
	owner := tailcfg.UserID(7)
	users := map[tailcfg.UserID]tailcfg.UserProfile{owner: {LoginName: "brian@example"}}
	if err := requireTagged(&ipnstate.Status{Self: &ipnstate.PeerStatus{HostName: "frosty", Tags: &tags}}); err != nil {
		t.Fatalf("tagged node refused: %v", err)
	}
	for name, st := range map[string]*ipnstate.Status{
		"nil status": nil,
		"no self":    {},
		"nil tags":   {Self: &ipnstate.PeerStatus{HostName: "frosty", UserID: owner}, User: users},
		"no tags":    {Self: &ipnstate.PeerStatus{HostName: "frosty", UserID: owner, Tags: &empty}, User: users},
	} {
		err := requireTagged(st)
		if err == nil {
			t.Errorf("%s: untagged node accepted", name)
			continue
		}
		if !strings.Contains(err.Error(), "untagged") {
			t.Errorf("%s: error %q does not say the node is untagged", name, err)
		}
	}
	err := requireTagged(&ipnstate.Status{Self: &ipnstate.PeerStatus{HostName: "frosty-hooks", UserID: owner}, User: users})
	if err == nil || !strings.Contains(err.Error(), "frosty-hooks") || !strings.Contains(err.Error(), "brian@example") {
		t.Fatalf("error should name the node and its owner, got %v", err)
	}
}
