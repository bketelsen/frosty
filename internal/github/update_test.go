package github

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestListCommentsRedactsCredentials(t *testing.T) {
	c := actionClient(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `[{"body":"echoed publish-secret ghp_example <!-- frosty-update old new -->"}]`)
	})
	got, err := c.ListComments(t.Context(), Token{Value: "publish-secret"}, "org/repo", 42)
	if err != nil || len(got) != 1 || strings.Contains(got[0], "publish-secret") || strings.Contains(got[0], "ghp_example") || !strings.Contains(got[0], "<!-- frosty-update old new -->") {
		t.Fatal("comments must preserve update markers without returning credentials")
	}
}
