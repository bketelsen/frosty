package ghread

import (
	"context"
	"errors"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

type Reader interface {
	JSON(ctx context.Context, repo, path string, q url.Values, out any) (more bool, err error)
	Text(ctx context.Context, repo, path string) (string, error)
}

var repoPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*/[a-z0-9_.-]{1,100}$`)

func ValidRepo(repo string) (string, error) {
	repo = strings.ToLower(repo)
	if !repoPattern.MatchString(repo) || strings.HasSuffix(repo, "/.") || strings.HasSuffix(repo, "/..") {
		return "", errors.New("invalid repository name")
	}
	return repo, nil
}

type HTTPError struct {
	Status int
	Path   string
}

func (e *HTTPError) Error() string { return "GitHub HTTP " + strconv.Itoa(e.Status) }
