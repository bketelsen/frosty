package agentapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/bketelsen/frosty/internal/ghread"
	"github.com/bketelsen/frosty/internal/redact"
)

func githubError(err error) error {
	var e *ghread.HTTPError
	if errors.As(err, &e) {
		return errors.New(e.Error())
	}
	return errors.New("GitHub request failed")
}

func (a *API) Evidence(ctx context.Context, repo, path string, q url.Values) (string, bool, error) {
	repo, err := ghread.ValidRepo(repo)
	if err != nil {
		return "", false, err
	}
	var body json.RawMessage
	more, err := a.gh.JSON(ctx, repo, path, q, &body)
	if err != nil {
		return "", false, githubError(err)
	}
	var text string
	if strings.HasPrefix(path, "/contents/") {
		var file struct{ Encoding, Content string }
		if json.Unmarshal(body, &file) != nil || file.Encoding != "base64" {
			return "", false, errors.New("expected a base64 file")
		}
		data, err := base64.StdEncoding.DecodeString(file.Content)
		if err != nil || !utf8.Valid(data) || strings.IndexByte(string(data), 0) >= 0 {
			return "", false, errors.New("expected a UTF-8 text file")
		}
		text = string(data)
	} else {
		text, _, err = redact.ScrubJSON(body)
		if err != nil {
			return "", false, err
		}
	}
	return redact.Untrusted("github:"+repo+path, text), more, nil
}

func (a *API) EvidenceText(ctx context.Context, repo, path string) (string, error) {
	repo, err := ghread.ValidRepo(repo)
	if err != nil {
		return "", err
	}
	text, err := a.gh.Text(ctx, repo, path)
	if err != nil {
		return "", githubError(err)
	}
	return redact.Untrusted("github:"+repo+path, text), nil
}
