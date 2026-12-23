// Package pipelines renders the inline pipelines covered by an approval.
package pipelines

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"text/template"
	"unicode"

	"go.yaml.in/yaml/v3"

	"github.com/bketelsen/frosty/internal/digest"
)

type Params struct {
	Coder, Reviewer, Check, BaseSHA, Title string
	MaxAttempts                            int
	UpdatePR                               bool
	// Version picks the templates. An approved plan keeps the version it
	// was approved with, so its pipelines never change under it (ADR-0021).
	Version int
}

// Version 0 is the original set. Version 1 makes reviews converge and scopes
// replay reviews to the replay (ADR-0021). Version 2 bounds the acceptance
// check to 20 minutes (ADR-0022). Version 3 bounds each implement attempt to
// 45 minutes and each review attempt to 20 (ADR-0025). Version 4 renders the
// same templates as version 3; the updater publishes a same-patch replay
// without a replay review (ADR-0026). Version 5 tells the implement and review
// stages that delegated_feedback is untrusted agent text (ADR-0032). New plans use Current.
const Current = 5

//go:embed implement.yaml review.yaml replay-review.yaml pr-review.yaml implement.v1.yaml review.v1.yaml replay-review.v1.yaml
var files embed.FS

func shellEscape(s string) string { return strings.ReplaceAll(s, "'", `'\''`) }

func shellquote(s string) string { return "'" + shellEscape(s) + "'" }

var templates = template.Must(template.New("pipelines").Funcs(template.FuncMap{
	"yamlquote":   yamlquote,
	"shellEscape": shellEscape,
	"shellquote":  shellquote,
}).ParseFS(files, "*.yaml"))

// JSON scalars are YAML scalars. Quote whole commands after shell escaping
// so a newline in the approved check can never introduce a YAML key.
func yamlquote(v any) (string, error) {
	b, err := json.Marshal(v)
	return string(b), err
}

func render(name, model string, p Params) (map[string]any, error) {
	if strings.IndexFunc(model, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) >= 0 {
		return nil, errors.New("model must not contain whitespace or control characters")
	}
	file := name
	switch p.Version {
	case 0:
	case 1, 2, 3, 4, 5:
		if name != "pr-review.yaml" {
			file = strings.TrimSuffix(name, ".yaml") + ".v1.yaml"
		}
	default:
		return nil, errors.New("unknown pipelines version")
	}
	var buf bytes.Buffer
	if err := templates.ExecuteTemplate(&buf, file, p); err != nil {
		return nil, err
	}
	var body map[string]any
	if err := yaml.Unmarshal(buf.Bytes(), &body); err != nil {
		return nil, err
	}
	// JSON can replace invalid UTF-8 and YAML can fold line breaks. Check the
	// parsed values at their destinations before approving or sending the body.
	stages, _ := body["stages"].([]any)
	if len(stages) != 1 {
		return nil, errors.New("expected a single pipeline stage")
	}
	stage, _ := stages[0].(map[string]any)
	if stage["model"] != model {
		return nil, errors.New("model changed during pipeline rendering")
	}
	if name == "implement.yaml" {
		if err := validateImplementation(stage, p); err != nil {
			return nil, err
		}
	}
	return body, nil
}

func validateImplementation(stage map[string]any, p Params) error {
	repair, _ := stage["on_verify_fail"].(map[string]any)
	if repair["max_attempts"] != p.MaxAttempts {
		return errors.New("attempt limit changed during pipeline rendering")
	}
	checks, _ := stage["verify"].([]any)
	command := func(i int, id string) string {
		if len(checks) <= i {
			return ""
		}
		check, _ := checks[i].(map[string]any)
		if check["id"] != id {
			return ""
		}
		run, _ := check["run"].(string)
		return run
	}
	candidate := command(0, "candidate")
	if !strings.Contains(candidate, "git rev-parse "+p.BaseSHA+"^{tree}") ||
		!strings.Contains(candidate, "\ncandidate=$(git commit-tree \"$tree\" -p "+p.BaseSHA+" -m "+shellquote(p.Title)+")\n") ||
		command(1, "changes") != "git diff --name-status "+p.BaseSHA+" HEAD" {
		return errors.New("base SHA or title changed during pipeline rendering")
	}
	_, tail, ok := strings.Cut(command(2, "acceptance"), "\ncd \"$clean\"\nbash -c '")
	if !ok || tail != shellEscape(p.Check)+"'\ngit diff --exit-code HEAD\ntest \"$(git rev-parse HEAD)\" = \"$candidate\"" {
		return errors.New("check changed during pipeline rendering")
	}
	return nil
}

var sha = regexp.MustCompile(`^[0-9a-f]{40}$`)

func Implement(p Params) (map[string]any, error) {
	// The base appears as an unquoted git argument in the approved commands.
	if !sha.MatchString(p.BaseSHA) {
		return nil, errors.New("invalid base SHA")
	}
	if p.MaxAttempts < 1 || p.MaxAttempts > 10 {
		return nil, errors.New("max attempts must be between 1 and 10")
	}
	if strings.IndexFunc(p.Check, func(r rune) bool { return r != '\t' && r != '\n' && unicode.IsControl(r) }) >= 0 {
		return nil, errors.New("check contains a disallowed control character")
	}
	if p.Title == "" {
		p.Title = "Frosty delivery candidate"
	}
	return render("implement.yaml", p.Coder, p)
}

// With no saved target, leave model selection to the Host project.
func PRReview(model string) (map[string]any, error) {
	if model != "" && !modelID.MatchString(model) {
		return nil, errors.New("invalid reviewer model")
	}
	body, err := render("pr-review.yaml", model, Params{Reviewer: model})
	if err == nil && model == "" {
		delete(body, "model")
		delete(body["stages"].([]any)[0].(map[string]any), "model")
	}
	return body, err
}

func Review(p Params) (map[string]any, error) {
	return render("review.yaml", p.Reviewer, p)
}

func ReplayReview(p Params) (map[string]any, error) {
	return render("replay-review.yaml", p.Reviewer, p)
}

var modelID = regexp.MustCompile(`^[^/[:space:]]+/[^[:space:]]+$`)

func Digest(p Params) (string, error) { return pipelineDigest(p, false) }

func ReplayDigest(p Params) (string, error) {
	p.UpdatePR = true
	return pipelineDigest(p, true)
}

func pipelineDigest(p Params, replay bool) (string, error) {
	if !modelID.MatchString(p.Coder) || !modelID.MatchString(p.Reviewer) || strings.EqualFold(p.Coder, p.Reviewer) {
		return "", errors.New("coder and reviewer must be distinct provider/model IDs")
	}
	implement, err := Implement(p)
	if err != nil {
		return "", err
	}
	review, err := Review(p)
	if err != nil {
		return "", err
	}
	defs := map[string]any{"implement": implement, "review": review}
	if replay {
		defs["replay"], err = ReplayReview(p)
		if err != nil {
			return "", err
		}
	}
	return digest.Of(defs)
}
