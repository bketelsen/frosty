// Package replay previews reviewed changes against a new base in a bare mirror.
package replay

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
)

type Outcome struct {
	Kind   string
	Commit string
	Paths  []string
	// SamePatch says the replayed commit changes exactly what the reviewed
	// head changed, with the same surrounding lines (equal git patch-id).
	SamePatch bool
}

var ErrBaseRewritten = errors.New("base branch was rewritten")

var commitID = regexp.MustCompile(`^[0-9a-f]{40}$`)

// Preview writes objects only. The caller pins a new commit for verification.
func Preview(ctx context.Context, gitDir, oldBase, newBase, head string) (Outcome, error) {
	if !commitID.MatchString(oldBase) || !commitID.MatchString(newBase) || !commitID.MatchString(head) {
		return Outcome{}, errors.New("invalid replay SHA")
	}
	// Do not let inherited git paths, identities, dates or user configuration
	// change either the repository or the object ID produced by a retry.
	git := func(args ...string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = gitDir
		cmd.Env = []string{"GIT_DIR=.", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_NO_REPLACE_OBJECTS=1"}
		return cmd
	}
	ancestor := func(base, tip string) (bool, error) {
		err := git("merge-base", "--is-ancestor", base, tip).Run()
		if exitOne(err) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("check replay ancestry: %w", err)
		}
		return true, nil
	}
	if ok, err := ancestor(oldBase, newBase); err != nil {
		return Outcome{}, err
	} else if !ok {
		return Outcome{}, ErrBaseRewritten
	}
	current, err := ancestor(newBase, head)
	if err != nil {
		return Outcome{}, err
	}
	if oldBase == newBase || current {
		return Outcome{Kind: "current"}, nil
	}

	merged, err := git("merge-tree", "--write-tree", "--merge-base="+oldBase, "--name-only", "--no-messages", "-z", newBase, head).Output()
	// With -z the first field is the tree ID and each remaining field is
	// one raw path. Paths can contain whitespace, including newlines.
	fields := strings.Split(strings.TrimSuffix(string(merged), "\x00"), "\x00")
	if exitOne(err) && len(fields) > 1 && commitID.MatchString(fields[0]) {
		return Outcome{Kind: "conflict", Paths: fields[1:]}, nil
	}
	if err != nil {
		return Outcome{}, fmt.Errorf("merge replay tree: %w", err)
	}
	if len(fields) != 1 || !commitID.MatchString(fields[0]) {
		return Outcome{}, errors.New("invalid replay tree")
	}
	tree := fields[0]
	baseTree, err := git("rev-parse", "--verify", newBase+"^{tree}").Output()
	if err != nil {
		return Outcome{}, fmt.Errorf("read base tree: %w", err)
	}
	if tree == strings.TrimSpace(string(baseTree)) {
		return Outcome{Kind: "already_included"}, nil
	}

	out, err := git("-c", "i18n.logOutputEncoding=UTF-8", "show", "-s", "--format=%cI%x00%an%x00%ae%x00%B", head).Output()
	if err != nil {
		return Outcome{}, fmt.Errorf("read reviewed commit metadata: %w", err)
	}
	metadata := strings.SplitN(string(out), "\x00", 4)
	if len(metadata) != 4 {
		return Outcome{}, errors.New("invalid reviewed commit metadata")
	}
	date, name, email, message := metadata[0], metadata[1], metadata[2], strings.TrimRight(metadata[3], "\n")
	cmd := git("-c", "i18n.commitEncoding=UTF-8", "commit-tree", tree, "-p", newBase, "-m", message)
	cmd.Env = append(cmd.Env,
		"GIT_AUTHOR_NAME="+name, "GIT_AUTHOR_EMAIL="+email, "GIT_AUTHOR_DATE="+date,
		"GIT_COMMITTER_NAME="+name, "GIT_COMMITTER_EMAIL="+email, "GIT_COMMITTER_DATE="+date)
	out, err = cmd.Output()
	if err != nil {
		return Outcome{}, fmt.Errorf("create replay commit: %w", err)
	}
	replayed := strings.TrimSpace(string(out))
	reviewedID, err := patchID(git, oldBase, head)
	if err != nil {
		return Outcome{}, err
	}
	replayedID, err := patchID(git, newBase, replayed)
	if err != nil {
		return Outcome{}, err
	}
	return Outcome{Kind: "needs_verification", Commit: replayed, SamePatch: reviewedID != "" && reviewedID == replayedID}, nil
}

// patchID hashes the change from one commit to another. --verbatim keeps
// whitespace, and the default context lines are part of the hash, so only a
// byte-identical change with the same surrounding lines matches.
func patchID(git func(...string) *exec.Cmd, from, to string) (string, error) {
	diff, err := git("diff-tree", "-p", "--no-color", "--full-index", "--no-renames", "--no-ext-diff", "--no-textconv", from, to).Output()
	if err != nil {
		return "", fmt.Errorf("diff replay patch: %w", err)
	}
	cmd := git("patch-id", "--verbatim")
	cmd.Stdin = bytes.NewReader(diff)
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("hash replay patch: %w", err)
	}
	id, _, _ := strings.Cut(strings.TrimSpace(string(out)), " ")
	if id != "" && !commitID.MatchString(id) {
		return "", errors.New("invalid patch ID")
	}
	return id, nil
}

func exitOne(err error) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && exit.ExitCode() == 1
}
