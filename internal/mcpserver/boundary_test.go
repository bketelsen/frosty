package mcpserver

import (
	"os/exec"
	"strings"
	"testing"
)

func TestAgentSideDoesNotImportHumanSide(t *testing.T) {
	cmd := exec.Command("go", "list", "-deps", "./internal/mcpserver", "./internal/agentapi")
	cmd.Dir = "../.."
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, dep := range strings.Fields(string(out)) {
		for _, pkg := range []string{"web", "humanapi", "passkey"} {
			if strings.HasPrefix(dep+"/", "github.com/bketelsen/frosty/internal/"+pkg+"/") {
				t.Error("forbidden dependency", dep)
			}
		}
	}
}
