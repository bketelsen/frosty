package ghread

import (
	"context"
	"net/url"
	"strconv"

	"github.com/bketelsen/frosty/internal/ghrepo"
)

type Reader interface {
	JSON(ctx context.Context, repo, path string, q url.Values, out any) (more bool, err error)
	Text(ctx context.Context, repo, path string) (string, error)
}

func ValidRepo(repo string) (string, error) { return ghrepo.Normalize(repo) }

type HTTPError struct {
	Status int
	Path   string
}

func (e *HTTPError) Error() string { return "GitHub HTTP " + strconv.Itoa(e.Status) }
