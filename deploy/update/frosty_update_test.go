// Package update tests deploy/update/frosty-update, the root script that
// installs new builds on the server (ADR-0017). It runs the real script with
// fake curl, gh, systemctl, install and sleep commands first on PATH.
package update

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const (
	oldSHA      = "1111111111111111111111111111111111111111"
	newSHA      = "2222222222222222222222222222222222222222"
	otherSHA    = "3333333333333333333333333333333333333333"
	releaseURL  = "https://api.github.com/repos/o/r/releases/tags/dev"
	downloadURL = "https://github.com/o/r/releases/download/dev/frosty-linux-amd64"
	restartBoth = "restart frosty-serve frosty-webhook\n"
	checkBoth   = "sleep 20\nis-active --quiet frosty-serve\nis-active --quiet frosty-webhook\n"
)

// The fakes keep their state in $FAKE. curl serves $FAKE/curl/<key>, where
// key is the URL with every byte other than a letter or digit replaced by _,
// and fails like curl -f when that file is missing.
var fakes = map[string]string{
	"curl": `#!/bin/bash
out=
while [ $# -gt 1 ]; do
	if [ "$1" = -o ]; then out=$2; shift; fi
	shift
done
echo "$1" >>"$FAKE/curl.log"
key=$(printf %s "$1" | tr -c 'A-Za-z0-9' '_')
[ -f "$FAKE/curl/$key" ] || { echo "curl: (22) 404" >&2; exit 22; }
if [ -n "$out" ]; then cp "$FAKE/curl/$key" "$out"; else cat "$FAKE/curl/$key"; fi
`,
	"gh": `#!/bin/bash
printf '%s\n' "$@" >"$FAKE/gh.args"
if [ -f "$FAKE/gh.fail" ]; then echo "verification failed" >&2; exit 1; fi
cat "$FAKE/gh.out"
`,
	// A restart job can succeed even if a process exits after launch.
	// Model its result separately from each unit's eventual active state.
	"systemctl": `#!/bin/bash
set -eu
echo "$*" >>"$FAKE/systemctl.log"
version=$("$FROSTY_UPDATE_BIN" version)
state="$FAKE/${version#frosty }"
case $1 in
restart)
	[[ "$*" == "restart frosty-serve frosty-webhook" ]] || exit 2
	[[ ! -f "$state.restart-fails" ]]
	;;
is-active)
	shift
	[[ $1 == --quiet ]] || exit 2
	shift
	# systemctl succeeds if ANY of the requested units is active.
	rc=3
	for unit in "$@"; do
		case $unit in frosty-serve|frosty-webhook) ;; *) exit 2 ;; esac
		if [[ ! -f "$state.$unit-inactive" ]]; then rc=0; fi
	done
	exit "$rc"
	;;
*) exit 2 ;;
esac
`,
	"install": `#!/bin/bash
mode=0755
while [ $# -gt 2 ]; do
	case $1 in -m) mode=$2; shift ;; -o | -g) shift ;; esac
	shift
done
cp "$1" "$2" && chmod "$mode" "$2"
`,
	"sleep": "#!/bin/sh\necho \"sleep $*\" >>\"$FAKE/systemctl.log\"\n",
}

type server struct {
	t     *testing.T
	fake  string
	bin   string
	state string
	path  string
}

func newServer(t *testing.T, installed string) *server {
	t.Helper()
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq is not installed")
	}
	root := t.TempDir()
	s := &server{
		t:     t,
		fake:  filepath.Join(root, "fake"),
		bin:   filepath.Join(root, "bin", "frosty"),
		state: filepath.Join(root, "state"),
	}
	fakebin := filepath.Join(root, "fakebin")
	for _, d := range []string{filepath.Join(s.fake, "curl"), fakebin, filepath.Dir(s.bin), s.state} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range fakes {
		s.write(filepath.Join(fakebin, name), []byte(body), 0o755)
	}
	s.write(s.bin, build(installed), 0o755)
	s.path = fakebin + string(os.PathListSeparator) + os.Getenv("PATH")
	return s
}

// build is a stand-in binary whose `frosty version` reports commit.
func build(commit string) []byte {
	return []byte("#!/bin/sh\necho \"frosty " + commit[:12] + "\"\n")
}

func (s *server) serviceFaults(commit string, faults ...string) {
	for _, fault := range faults {
		s.write(filepath.Join(s.fake, commit[:12]+"."+fault), nil, 0o644)
	}
}

func (s *server) write(path string, data []byte, mode os.FileMode) {
	s.t.Helper()
	if err := os.WriteFile(path, data, mode); err != nil {
		s.t.Fatal(err)
	}
}

func (s *server) respond(url string, body []byte) {
	key := []byte(url)
	for i, c := range key {
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') {
			key[i] = '_'
		}
	}
	s.write(filepath.Join(s.fake, "curl", string(key)), body, 0o644)
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// publish makes the dev release target commit, serving binary as its asset.
// attested says whether GitHub has an attestation for the binary.
func (s *server) publish(commit string, binary []byte, attested bool) {
	s.respond(releaseURL, mustJSON(s.t, map[string]any{
		"target_commitish": commit,
		"assets": []map[string]string{
			{"name": "frosty-linux-amd64.sha256", "browser_download_url": downloadURL + ".sha256"},
			{"name": "frosty-linux-amd64", "browser_download_url": downloadURL},
		},
	}))
	s.respond(downloadURL, binary)
	if attested {
		sum := sha256.Sum256(binary)
		s.respond("https://api.github.com/repos/o/r/attestations/sha256:"+hex.EncodeToString(sum[:]),
			[]byte(`{"attestations":[{"bundle":{"mediaType":"application/vnd.dev.sigstore.bundle.v0.3+json"}}]}`))
	}
}

// verifies makes gh attestation verify succeed and report commit.
func (s *server) verifies(commit string) {
	s.write(filepath.Join(s.fake, "gh.out"), mustJSON(s.t, []any{map[string]any{
		"verificationResult": map[string]any{"statement": map[string]any{"predicate": map[string]any{
			"buildDefinition": map[string]any{"resolvedDependencies": []any{
				map[string]any{"digest": map[string]any{"gitCommit": commit}},
			}},
		}}},
	}}), 0o644)
}

func (s *server) compares(base, head, status string) {
	s.respond("https://api.github.com/repos/o/r/compare/"+base[:12]+"..."+head,
		mustJSON(s.t, map[string]string{"status": status}))
}

func (s *server) run() (string, error) {
	cmd := exec.Command("bash", "frosty-update")
	cmd.Env = append(os.Environ(),
		"PATH="+s.path,
		"FAKE="+s.fake,
		"FROSTY_UPDATE_REPO=o/r",
		"FROSTY_UPDATE_BIN="+s.bin,
		"STATE_DIRECTORY="+s.state,
	)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (s *server) read(name string) string {
	b, err := os.ReadFile(filepath.Join(s.fake, name))
	if err != nil && !os.IsNotExist(err) {
		s.t.Fatal(err)
	}
	return string(b)
}

func (s *server) installed() string {
	b, err := os.ReadFile(s.bin)
	if err != nil {
		s.t.Fatal(err)
	}
	return string(b)
}

func (s *server) reset() {
	for _, f := range []string{"curl.log", "systemctl.log", "gh.args"} {
		_ = os.Remove(filepath.Join(s.fake, f))
	}
}

func TestInstallsAVerifiedNewerBuild(t *testing.T) {
	s := newServer(t, oldSHA)
	s.publish(newSHA, build(newSHA), true)
	s.verifies(newSHA)
	s.compares(oldSHA, newSHA, "ahead")

	out, err := s.run()
	if err != nil {
		t.Fatalf("run: %v\n%s", err, out)
	}
	if got := s.installed(); got != string(build(newSHA)) {
		t.Fatalf("installed %q, want the new build", got)
	}
	prev, err := os.ReadFile(s.bin + ".prev")
	if err != nil || string(prev) != string(build(oldSHA)) {
		t.Fatalf("previous binary not kept: %q, %v", prev, err)
	}
	if log := s.read("systemctl.log"); log != restartBoth+checkBoth {
		t.Fatalf("systemctl calls:\n%s", log)
	}
	args := s.read("gh.args")
	for _, want := range []string{
		"attestation\nverify\n",
		"\n--repo\no/r\n",
		"\n--signer-workflow\no/r/.github/workflows/ci.yml\n",
		"\n--source-ref\nrefs/heads/main\n",
		"\n--deny-self-hosted-runners\n",
		"\n--bundle\n",
	} {
		if !strings.Contains(args, want) {
			t.Errorf("gh args lack %q:\n%s", want, args)
		}
	}
	if !strings.Contains(out, "installed "+newSHA) {
		t.Errorf("output: %s", out)
	}
}

func TestDoesNothingWhenTheReleaseIsInstalled(t *testing.T) {
	s := newServer(t, oldSHA)
	s.publish(oldSHA, build(oldSHA), true)

	if out, err := s.run(); err != nil || out != "" {
		t.Fatalf("run: %v, output %q", err, out)
	}
	if log := s.read("curl.log"); log != releaseURL+"\n" {
		t.Fatalf("requests beyond the release:\n%s", log)
	}
	if log := s.read("systemctl.log"); log != "" {
		t.Fatalf("systemctl called:\n%s", log)
	}
}

func TestRefusesBuildsItCannotVerify(t *testing.T) {
	for _, tc := range []struct {
		name     string
		attested bool
		gh       func(*server)
		want     string
	}{
		{"no attestation", false, func(s *server) { s.verifies(newSHA) }, "has no attestation"},
		{"provenance does not verify", true, func(s *server) {
			s.write(filepath.Join(s.fake, "gh.fail"), nil, 0o644)
		}, "build provenance did not verify"},
		{"attested commit is not the release target", true, func(s *server) { s.verifies(otherSHA) },
			"is not the release target"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newServer(t, oldSHA)
			s.publish(newSHA, build(newSHA), tc.attested)
			tc.gh(s)
			s.compares(oldSHA, newSHA, "ahead")

			out, err := s.run()
			if err == nil || !strings.Contains(out, tc.want) {
				t.Fatalf("run: %v, output %q, want an error with %q", err, out, tc.want)
			}
			if got := s.installed(); got != string(build(oldSHA)) {
				t.Fatalf("binary replaced: %q", got)
			}
			if log := s.read("systemctl.log"); log != "" {
				t.Fatalf("systemctl called:\n%s", log)
			}
		})
	}
}

func TestNeverInstallsAnOlderOrUnrelatedBuild(t *testing.T) {
	for _, status := range []string{"behind", "diverged", "identical"} {
		t.Run(status, func(t *testing.T) {
			s := newServer(t, oldSHA)
			s.publish(newSHA, build(newSHA), true)
			s.verifies(newSHA)
			s.compares(oldSHA, newSHA, status)

			out, err := s.run()
			if err != nil || !strings.Contains(out, "skipped "+newSHA+": it is "+status) {
				t.Fatalf("run: %v, output %q", err, out)
			}
			if got := s.installed(); got != string(build(oldSHA)) {
				t.Fatalf("binary replaced: %q", got)
			}
		})
	}
}

func TestFailsWhenItCannotCompareCommits(t *testing.T) {
	s := newServer(t, oldSHA)
	s.publish(newSHA, build(newSHA), true)
	s.verifies(newSHA)

	out, err := s.run()
	if err == nil || !strings.Contains(out, "could not compare") {
		t.Fatalf("run: %v, output %q", err, out)
	}
	if got := s.installed(); got != string(build(oldSHA)) {
		t.Fatalf("binary replaced: %q", got)
	}
}

func (s *server) requireFailedUpgrade(out string, err error) {
	s.t.Helper()
	if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 1 {
		s.t.Fatalf("run: %v, want exit 1\n%s", err, out)
	}
	if got := s.installed(); got != string(build(oldSHA)) {
		s.t.Fatalf("previous binary not restored: %q\n%s", got, out)
	}
	failed, err := os.ReadFile(filepath.Join(s.state, "failed"))
	if err != nil || string(failed) != newSHA+"\n" {
		s.t.Fatalf("failed commit not recorded: %q, %v", failed, err)
	}
}

func TestUnhealthyUpgradeRestartsPreviousBuild(t *testing.T) {
	for _, tc := range []struct {
		fault string
		want  string
		calls string
	}{
		{"frosty-serve-inactive", "upgrade: frosty-serve is not active", restartBoth + checkBoth},
		{"frosty-webhook-inactive", "upgrade: frosty-webhook is not active", restartBoth + checkBoth},
		{"restart-fails", "upgrade: could not restart", restartBoth},
	} {
		t.Run(tc.fault, func(t *testing.T) {
			s := newServer(t, oldSHA)
			s.publish(newSHA, build(newSHA), true)
			s.verifies(newSHA)
			s.compares(oldSHA, newSHA, "ahead")
			s.serviceFaults(newSHA, tc.fault)

			out, err := s.run()
			s.requireFailedUpgrade(out, err)
			if !strings.Contains(out, tc.want) || !strings.Contains(out, "restored "+oldSHA[:12]+"; both services are active") {
				t.Fatalf("want upgrade failure and confirmed recovery:\n%s", out)
			}
			if log := s.read("systemctl.log"); log != tc.calls+restartBoth+checkBoth {
				t.Fatalf("systemctl calls:\n%s", log)
			}
		})
	}
}

func TestReportsUnsuccessfulRollback(t *testing.T) {
	for _, tc := range []struct {
		fault string
		want  string
		calls string
	}{
		{"frosty-serve-inactive", "rollback: frosty-serve is not active", restartBoth + checkBoth},
		{"restart-fails", "rollback: could not restart", restartBoth},
	} {
		t.Run(tc.fault, func(t *testing.T) {
			s := newServer(t, oldSHA)
			s.publish(newSHA, build(newSHA), true)
			s.verifies(newSHA)
			s.compares(oldSHA, newSHA, "ahead")
			// Take both new units down so we reach rollback even when testing
			// against the old updater's any-active check.
			s.serviceFaults(newSHA, "frosty-serve-inactive", "frosty-webhook-inactive")
			s.serviceFaults(oldSHA, tc.fault)

			out, err := s.run()
			s.requireFailedUpgrade(out, err)
			if !strings.Contains(out, tc.want) || !strings.Contains(out, "manual recovery required") ||
				strings.Contains(out, "both services are active") {
				t.Fatalf("want explicit rollback failure without a recovery claim:\n%s", out)
			}
			if log := s.read("systemctl.log"); log != restartBoth+checkBoth+tc.calls {
				t.Fatalf("systemctl calls:\n%s", log)
			}
		})
	}
}

func TestRestoresABuildThatDoesNotStartAndSkipsIt(t *testing.T) {
	s := newServer(t, oldSHA)
	s.publish(newSHA, build(newSHA), true)
	s.verifies(newSHA)
	s.compares(oldSHA, newSHA, "ahead")
	s.serviceFaults(newSHA, "frosty-serve-inactive", "frosty-webhook-inactive")

	out, err := s.run()
	s.requireFailedUpgrade(out, err)

	// The next run skips the same commit without downloading it.
	s.reset()
	if out, err := s.run(); err != nil || out != "" {
		t.Fatalf("second run: %v, output %q", err, out)
	}
	if log := s.read("curl.log"); log != releaseURL+"\n" {
		t.Fatalf("second run downloaded:\n%s", log)
	}

	// A newer commit on main is tried as usual.
	s.reset()
	s.publish(otherSHA, build(otherSHA), true)
	s.verifies(otherSHA)
	s.compares(oldSHA, otherSHA, "ahead")
	if out, err := s.run(); err != nil {
		t.Fatalf("third run: %v\n%s", err, out)
	}
	if got := s.installed(); got != string(build(otherSHA)) {
		t.Fatalf("newer build not installed: %q", got)
	}
}

func TestRejectsAnInstalledBinaryWithoutACommit(t *testing.T) {
	s := newServer(t, oldSHA)
	s.write(s.bin, []byte("#!/bin/sh\necho \"frosty dev\"\n"), 0o755)

	out, err := s.run()
	if err == nil || !strings.Contains(out, "reports no commit") {
		t.Fatalf("run: %v, output %q", err, out)
	}
	if log := s.read("curl.log"); log != "" {
		t.Fatalf("requests made:\n%s", log)
	}
}
