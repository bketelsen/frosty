package github

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
)

func TestAddLabelSendsName(t *testing.T) {
	c := actionClient(t, func(w http.ResponseWriter, r *http.Request) {
		var b struct{ Labels []string }
		if r.Method != "POST" || r.URL.Path != "/repos/org/repo/issues/42/labels" || r.Header.Get("Authorization") != "Bearer publish" ||
			json.NewDecoder(r.Body).Decode(&b) != nil || !slices.Equal(b.Labels, []string{"ready-for-human"}) {
			t.Error("invalid label request")
		}
		writeFakeJSON(t, w, 200, []map[string]string{{"name": "ready-for-human"}})
	})
	if err := c.AddLabel(t.Context(), Token{Value: "publish"}, "Org/Repo", 42, "ready-for-human"); err != nil {
		t.Fatal(err)
	}
}

// Removing a label the PR no longer carries is the state Frosty wanted.
func TestRemoveLabelToleratesMissingLabel(t *testing.T) {
	for _, status := range []int{200, 404} {
		c := actionClient(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "DELETE" || r.URL.EscapedPath() != "/repos/org/repo/issues/42/labels/ready-for-human" || r.Header.Get("Authorization") != "Bearer publish" {
				t.Error("invalid unlabel request", r.Method, r.URL.EscapedPath())
			}
			writeFakeJSON(t, w, status, map[string]string{"message": "Label does not exist"})
		})
		if err := c.RemoveLabel(t.Context(), Token{Value: "publish"}, "org/repo", 42, "ready-for-human"); err != nil {
			t.Fatal(status, err)
		}
	}
	c := actionClient(t, func(w http.ResponseWriter, r *http.Request) {
		writeFakeJSON(t, w, 403, map[string]string{"message": "Resource not accessible by integration"})
	})
	if err := c.RemoveLabel(t.Context(), Token{Value: "publish"}, "org/repo", 42, "ready-for-human"); err == nil {
		t.Fatal("ignored a refusal")
	}
}
