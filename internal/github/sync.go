package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/bketelsen/frosty/internal/store"
)

type InstallStore interface {
	ReplaceInstallationRepos(ctx context.Context, app string, installationID int64, account string, repos []store.InstallationRepo) error
}

type installationSnapshot struct {
	id      int64
	account string
	repos   []store.InstallationRepo
}

func (c *Client) SyncInstallations(ctx context.Context, st InstallStore) error {
	// Scheduled and webhook-triggered syncs must apply snapshots in discovery order.
	select {
	case c.cache.syncInstalls <- struct{}{}:
		defer func() { <-c.cache.syncInstalls }()
	case <-ctx.Done():
		return ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	var failures []error
	for _, app := range c.apps {
		if app == nil {
			failures = append(failures, errors.New("github: missing app"))
			continue
		}
		if err := c.syncApp(ctx, st, app); err != nil {
			if ctx.Err() != nil {
				return errors.Join(append(failures, ctx.Err())...)
			}
			// The joined error goes to the service log. Discard external error text.
			var apiErr *APIError
			if errors.As(err, &apiErr) {
				failures = append(failures, fmt.Errorf("app %q: HTTP %d", app.Name, apiErr.Status))
			} else {
				failures = append(failures, fmt.Errorf("app %q: sync failed", app.Name))
			}
		}
	}
	return errors.Join(failures...)
}

func (c *Client) syncApp(ctx context.Context, st InstallStore, app *App) error {
	jwt, err := c.AppJWT(app)
	if err != nil {
		return err
	}
	var snapshots []installationSnapshot
	present := make(map[int64]bool)
	err = c.syncPages(ctx, jwt, "/app/installations", func(raw json.RawMessage) error {
		var installations []struct {
			ID      int64 `json:"id"`
			Account struct {
				Login string `json:"login"`
			} `json:"account"`
		}
		if json.Unmarshal(raw, &installations) != nil || installations == nil {
			return errors.New("github: invalid app installation list")
		}
		for _, installation := range installations {
			id := installation.ID
			account := installation.Account.Login
			if id <= 0 || strings.TrimSpace(account) == "" || present[id] {
				return errors.New("github: invalid or duplicate app installation")
			}
			present[id] = true
			snapshots = append(snapshots, installationSnapshot{id: id, account: account})
		}
		return nil
	})
	if err != nil {
		return err
	}

	for i := range snapshots {
		snapshot := &snapshots[i]
		token, err := c.InstallationToken(ctx, app, snapshot.id, nil, Permissions{"metadata": "read"})
		if err != nil {
			return err
		}
		err = c.syncPages(ctx, token.Value, "/installation/repositories", func(raw json.RawMessage) error {
			var page struct {
				Repos []struct {
					FullName      string `json:"full_name"`
					DefaultBranch string `json:"default_branch"`
					Private       bool   `json:"private"`
				} `json:"repositories"`
			}
			if json.Unmarshal(raw, &page) != nil || page.Repos == nil {
				return errors.New("github: invalid installation repository list")
			}
			for _, repo := range page.Repos {
				name, err := normalizeRepo(repo.FullName)
				if err != nil {
					return err
				}
				snapshot.repos = append(snapshot.repos, store.InstallationRepo{
					FullName: name, DefaultBranch: repo.DefaultBranch, Private: repo.Private,
				})
			}
			return nil
		})
		if err != nil {
			return err
		}
	}

	// Reconcile removed installations when the store can enumerate existing rows.
	if reader, ok := st.(interface {
		InstallationRepos(context.Context) ([]store.InstallationRepo, error)
	}); ok {
		previous, err := reader.InstallationRepos(ctx)
		if err != nil {
			return err
		}
		for _, repo := range previous {
			id := repo.InstallationID
			if repo.App == app.Name && !present[id] {
				snapshots = append(snapshots, installationSnapshot{id: id, account: repo.Account})
				present[id] = true
			}
		}
	}

	for _, snapshot := range snapshots {
		if err := st.ReplaceInstallationRepos(ctx, app.Name, snapshot.id, snapshot.account, snapshot.repos); err != nil {
			return err
		}
	}
	return nil
}

func (c *Client) syncPages(ctx context.Context, token, path string, read func(json.RawMessage) error) error {
	path, query, _ := strings.Cut(path, "?")
	filters, err := url.ParseQuery(query)
	if err != nil {
		return err
	}
	seen := make(map[string]bool)
	for page := path + "?per_page=100"; page != ""; {
		// Keep the original filters even if a pagination link omits them.
		if len(filters) > 0 {
			u, err := url.Parse(page)
			if err != nil {
				return err
			}
			q := u.Query()
			for k, v := range filters {
				q[k] = v
			}
			page = path + "?" + q.Encode()
		}
		if seen[page] {
			return errors.New("github: repeated pagination link")
		}
		seen[page] = true
		var body json.RawMessage
		header, err := c.REST(ctx, token, http.MethodGet, page, nil, &body)
		if err != nil {
			return err
		}
		if err := read(body); err != nil {
			return err
		}

		currentURL, err := relativeEndpoint(c.apiURL, page)
		if err != nil {
			return err
		}
		page, err = nextSyncPage(header.Values("Link"), currentURL, path)
		if err != nil {
			return err
		}
	}
	return nil
}

func nextSyncPage(links []string, currentURL, path string) (string, error) {
	const invalidLink = "github: invalid pagination link"
	var next string
	for _, line := range links {
		for line = strings.TrimSpace(line); line != ""; line = strings.TrimSpace(line) {
			target, rest, ok := strings.Cut(line, ">")
			if !ok || !strings.HasPrefix(target, "<") {
				return "", errors.New(invalidLink)
			}
			parameters, remaining := cutLinkParameters(rest)
			line = remaining
			_, attributes, err := mime.ParseMediaType("link" + parameters)
			if err != nil {
				return "", errors.New(invalidLink)
			}
			for _, relation := range strings.Fields(attributes["rel"]) {
				if relation != "next" {
					continue
				}
				current, err := url.Parse(currentURL)
				if err != nil {
					return "", errors.New(invalidLink)
				}
				ref, err := url.Parse(strings.TrimPrefix(target, "<"))
				if err != nil || ref.User != nil || ref.Fragment != "" || next != "" {
					return "", errors.New(invalidLink)
				}
				resolved := current.ResolveReference(ref)
				if resolved.Scheme != current.Scheme || resolved.Host != current.Host || resolved.User != nil ||
					!samePagePath(current.EscapedPath(), resolved.EscapedPath(), path) || resolved.RawQuery == "" {
					return "", errors.New(invalidLink)
				}
				next = path + "?" + resolved.RawQuery
			}
		}
	}
	return next, nil
}

var numericRepoPath = regexp.MustCompile(`^/repositories/[0-9]+/`)

// GitHub can use a numeric repository URL in Link. Only take the query
// from it, keeping the original repository, ref and endpoint for every GET.
func samePagePath(current, next, path string) bool {
	if current == next {
		return true
	}
	prefix, ok := strings.CutSuffix(current, path)
	if !ok || !strings.HasPrefix(path, "/repos/") || !strings.HasPrefix(next, prefix) {
		return false
	}
	parts := strings.SplitN(path, "/", 5)
	next = strings.TrimPrefix(next, prefix)
	alias := numericRepoPath.FindString(next)
	return len(parts) == 5 && alias != "" && strings.TrimPrefix(next, alias) == parts[4]
}

// Commas inside quoted attribute values do not separate links.
func cutLinkParameters(s string) (string, string) {
	quoted := false
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '"':
			quoted = !quoted
		case '\\':
			if quoted {
				i++
			}
		case ',':
			if !quoted {
				return s[:i], s[i+1:]
			}
		}
	}
	return s, ""
}
