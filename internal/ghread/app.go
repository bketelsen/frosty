package ghread

import (
	"context"
	"errors"
	"net/url"

	"github.com/bketelsen/frosty/internal/github"
)

// App uses a repository-scoped read token when an App is installed.
type App struct {
	Anonymous
	Client *github.Client
}

func (a App) token(ctx context.Context, repo string) (github.Token, error) {
	repo, err := ValidRepo(repo)
	if err != nil {
		return github.Token{}, err
	}
	token, err := a.Client.RepoToken(ctx, repo, github.ReadPermissions)
	if errors.Is(err, github.ErrNotInstalled) {
		return github.Token{}, nil
	}
	if err != nil {
		if ctx.Err() != nil {
			return github.Token{}, ctx.Err()
		}
		// Installation lookup errors may include text supplied by the API.
		return github.Token{}, errors.New("could not obtain GitHub read token")
	}
	return token, nil
}

func (a App) JSON(ctx context.Context, repo, path string, q url.Values, out any) (bool, error) {
	token, err := a.token(ctx, repo)
	if err != nil {
		return false, err
	}
	return a.json(ctx, repo, path, q, out, token)
}

func (a App) Text(ctx context.Context, repo, path string) (string, error) {
	token, err := a.token(ctx, repo)
	if err != nil {
		return "", err
	}
	return a.text(ctx, repo, path, token)
}
