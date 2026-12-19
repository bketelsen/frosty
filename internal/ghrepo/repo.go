// Package ghrepo validates GitHub repository names shared by storage and readers.
package ghrepo

import (
	"errors"
	"regexp"
	"strings"
)

var repoPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*/[a-z0-9_.-]{1,100}$`)

func Normalize(repo string) (string, error) {
	repo = strings.ToLower(repo)
	if !repoPattern.MatchString(repo) || strings.HasSuffix(repo, "/.") || strings.HasSuffix(repo, "/..") {
		return "", errors.New("invalid repository name")
	}
	return repo, nil
}
