package tsauth

import (
	"context"
	"errors"
	"slices"
	"strings"
)

type Identity struct {
	Login, Node string
	Tags        []string
}

func (i Identity) Tagged() bool { return len(i.Tags) > 0 }

type WhoIser interface {
	WhoIs(ctx context.Context, remoteAddr string) (Identity, error)
}

// Static supplies a fixed identity for tests and loopback development only.
type Static struct{ ID Identity }

func (s Static) WhoIs(context.Context, string) (Identity, error) { return s.ID, nil }

type identityKey struct{}

func WithIdentity(ctx context.Context, id Identity) context.Context {
	return context.WithValue(ctx, identityKey{}, id)
}

func FromContext(ctx context.Context) (Identity, bool) {
	id, ok := ctx.Value(identityKey{}).(Identity)
	return id, ok
}

type Rule func(Identity) error

func OwnerRule(owner string) Rule {
	return func(id Identity) error {
		if id.Tagged() {
			return errors.New("tagged node")
		}
		if id.Login == "" || !strings.EqualFold(id.Login, owner) {
			return errors.New("login is not the owner")
		}
		return nil
	}
}

func MCPRule(owner string, nodes []string) Rule {
	checkOwner := OwnerRule(owner)
	checkNode := NodeRule(nodes, nil)
	return func(id Identity) error {
		if err := checkOwner(id); err != nil {
			return err
		}
		return checkNode(id)
	}
}

func NodeRule(nodes, tags []string) Rule {
	return func(id Identity) error {
		for _, node := range nodes {
			if node != "" && strings.EqualFold(id.Node, node) {
				return nil
			}
		}
		for _, tag := range id.Tags {
			if tag != "" && slices.Contains(tags, tag) {
				return nil
			}
		}
		return errors.New("node and tags are not allowed")
	}
}
