package proof

import (
	"slices"
	"testing"
)

func TestWorkflowPathsReadsGitNameStatus(t *testing.T) {
	changes := "M\t.github/workflows/ci.yml\n" +
		"A\t.github/workflows/nested/new.yaml\n" +
		"D\t.github/workflows/old.yml\n" +
		"R100\t.github/workflows/moved.yml\tdocs/moved.yml\n" +
		"R090\tdocs/in.yml\t.github/workflows/in.yml\n" +
		"M\t\".github/workflows/sp\\303\\251cial.yml\"\n" +
		"M\t.github/dependabot.yml\n" +
		"M\tdocs/.github/workflows/example.yml\n" +
		"A\t.github/workflows-old/notes.md\n" +
		"M\tREADME.md"
	want := []string{
		".github/workflows/ci.yml",
		".github/workflows/nested/new.yaml",
		".github/workflows/old.yml",
		".github/workflows/moved.yml",
		".github/workflows/in.yml",
		".github/workflows/spécial.yml",
	}
	if got := WorkflowPaths(changes); !slices.Equal(got, want) {
		t.Fatalf("got %q", got)
	}
}

func TestWorkflowPathsIgnoresOtherChanges(t *testing.T) {
	for _, changes := range []string{"", "M\tREADME.md", "A\t.github/CODEOWNERS\nM\tMakefile"} {
		if got := WorkflowPaths(changes); len(got) != 0 {
			t.Errorf("%q: got %q", changes, got)
		}
	}
}

func TestWorkflowRefusalNamesTheFiles(t *testing.T) {
	one := WorkflowRefusal([]string{".github/workflows/pr-title.yml"})
	if one != "The change edits .github/workflows/pr-title.yml. Frosty does not publish workflow changes; make this one by hand" {
		t.Fatal(one)
	}
	three := WorkflowRefusal([]string{".github/workflows/a.yml", ".github/workflows/b.yml", ".github/workflows/c.yml"})
	if three != "The change edits .github/workflows/a.yml and 2 more workflow files. Frosty does not publish workflow changes; make this one by hand" {
		t.Fatal(three)
	}
}
