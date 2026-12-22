package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/bketelsen/frosty/internal/ghrepo"
)

type Config struct {
	OwnerLogin string    `toml:"owner_login"`
	DataDir    string    `toml:"data_dir"`
	Tailnet    Tailnet   `toml:"tailnet"`
	MCP        MCP       `toml:"mcp"`
	Limits     Limits    `toml:"limits"`
	Webhook    Webhook   `toml:"webhook"`
	GitHub     GitHub    `toml:"github"`
	Apps       []App     `toml:"apps"`
	Stageflow  Stageflow `toml:"stageflow"`

	// DraftCITimeouts replaces Limits.CITimeout for the draft CI wait of the named
	// repositories (ADR-0030). Load normalizes the keys. The merge wait never
	// reads it.
	DraftCITimeouts map[string]Duration `toml:"draft_ci_timeouts"`

	stageflowPresent bool
}

type Tailnet struct {
	Hostname    string `toml:"hostname"`
	StateDir    string `toml:"state_dir"`
	AuthKeyFile string `toml:"auth_key_file"`
}

type MCP struct {
	AllowedNodes []string `toml:"allowed_nodes"`
}

type Limits struct {
	MaxTasks        int      `toml:"max_tasks"`
	MaxTasksPerRepo int      `toml:"max_tasks_per_repo"`
	Budget          int      `toml:"budget"`
	CITimeout       Duration `toml:"ci_timeout"`
}

const (
	minCITimeout = 5 * time.Minute
	// A mistyped override must not leave a task waiting for days. This also
	// stays below the 24 hours a carried approval lasts (ADR-0024).
	maxDraftCITimeout = 12 * time.Hour
)

type Webhook struct {
	Hostname     string   `toml:"hostname"`
	StateDir     string   `toml:"state_dir"`
	AuthKeyFile  string   `toml:"auth_key_file"`
	Socket       string   `toml:"socket"`
	AllowedNodes []string `toml:"allowed_nodes"`
	AllowedTags  []string `toml:"allowed_tags"`
}

type GitHub struct {
	UserLogin string `toml:"user_login"`
	APIURL    string `toml:"api_url"`
	WebURL    string `toml:"web_url"`
}

type App struct {
	Name              string `toml:"name"`
	Account           string `toml:"account"`
	AppID             int64  `toml:"app_id"`
	ClientID          string `toml:"client_id"`
	PrivateKeyFile    string `toml:"private_key_file"`
	ClientSecretFile  string `toml:"client_secret_file"`
	WebhookSecretFile string `toml:"webhook_secret_file"`
}

type Stageflow struct {
	MCPURL       string `toml:"mcp_url"`
	TokenFile    string `toml:"token_file"`
	ProjectRoot  string `toml:"project_root"`
	StageAccount string `toml:"stage_account"`
	// MinFreeGB is the free space project_root's filesystem needs before a
	// run starts (default 5).
	MinFreeGB int `toml:"min_free_gb"`
}

type Duration struct{ time.Duration }

func (d *Duration) UnmarshalText(text []byte) error {
	v, err := time.ParseDuration(string(text))
	if err != nil {
		return errors.New("invalid duration")
	}
	d.Duration = v
	return nil
}

func Load(path string) (*Config, error) {
	// Decode over defaults so explicit zero limits still fail validation.
	c := &Config{
		Tailnet: Tailnet{Hostname: "frosty"},
		Limits:  Limits{MaxTasks: 4, MaxTasksPerRepo: 2, Budget: 4, CITimeout: Duration{45 * time.Minute}},
		Webhook: Webhook{Hostname: "frosty-hooks", Socket: "/run/frosty/events.sock"},
		GitHub:  GitHub{APIURL: "https://api.github.com", WebURL: "https://github.com"},
	}
	md, err := toml.DecodeFile(path, c)
	if err != nil {
		// Decoder diagnostics can include the source value.
		var fileErr *os.PathError
		if errors.As(err, &fileErr) {
			return nil, fileErr
		}
		var parseErr toml.ParseError
		if errors.As(err, &parseErr) {
			err := fmt.Errorf("%s:%d: invalid TOML", path, parseErr.Position.Line)
			// LastKey may hold unquoted names or lack its table, so name only
			// the settings it starts with.
			if known, _ := splitSettings(strings.Split(parseErr.LastKey, ".")); len(known) > 0 {
				err = fmt.Errorf("%w near %q", err, strings.Join(known, "."))
			}
			return nil, err
		}
		return nil, fmt.Errorf("%s: invalid configuration value", path)
	}
	// Check these first: the decoder reports the entries of a table of the
	// wrong type as unknown keys, and their names must not be shown.
	if err := c.normalizeDraftCITimeouts(md); err != nil {
		return nil, err
	}
	if keys := md.Undecoded(); len(keys) > 0 {
		return nil, fmt.Errorf("%s: unknown key%s", path, describeUnknown(keys[0]))
	}
	c.stageflowPresent = md.IsDefined("stageflow")
	if !md.IsDefined("tailnet", "state_dir") {
		c.Tailnet.StateDir = filepath.Join(c.DataDir, "tsnet")
	}
	switch {
	case c.Limits.MaxTasks < 1:
		return nil, errors.New("limits.max_tasks must be positive")
	case c.Limits.MaxTasksPerRepo < 1 || c.Limits.MaxTasksPerRepo > c.Limits.MaxTasks:
		return nil, errors.New("limits.max_tasks_per_repo must be between 1 and max_tasks")
	case c.Limits.Budget < 1 || c.Limits.Budget > 10:
		return nil, errors.New("limits.budget must be between 1 and 10")
	case c.Limits.CITimeout.Duration < minCITimeout:
		return nil, errors.New("limits.ci_timeout must be at least 5 minutes")
	}
	seen := make(map[string]bool)
	for _, app := range c.Apps {
		if strings.TrimSpace(app.Name) == "" {
			return nil, errors.New("apps.name is required")
		}
		if seen[app.Name] {
			return nil, fmt.Errorf("duplicate apps.name %q", app.Name)
		}
		seen[app.Name] = true
	}
	return c, nil
}

// splitSettings returns the leading names in key that are settings of Config,
// matched without case as the decoder does, and the names after them. The rest
// can be anything the operator typed, a credential included. The entries of a
// map are never settings.
func splitSettings(key []string) (known, rest []string) {
	t := reflect.TypeFor[Config]()
next:
	for i, name := range key {
		if t.Kind() == reflect.Slice {
			t = t.Elem()
		}
		if t.Kind() == reflect.Struct {
			for f := range t.Fields() {
				if tag := f.Tag.Get("toml"); tag != "" && strings.EqualFold(tag, name) {
					t = f.Type
					continue next
				}
			}
		}
		return key[:i], key[i:]
	}
	return key, nil
}

var bareKey = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// describeUnknown names the first unknown part of a key, which is what a
// misspelled setting or table needs. It leaves out names below that part and
// quoted names, which no setting has.
func describeUnknown(key toml.Key) string {
	known, rest := splitSettings(key)
	if len(rest) > 0 && bareKey.MatchString(rest[0]) {
		return " " + strings.Join(key[:len(known)+1], ".")
	}
	if len(known) > 0 {
		return " in " + strings.Join(known, ".")
	}
	return ""
}

// normalizeDraftCITimeouts walks the keys in file order, not the decoded map:
// the decoder also matches table names without case, so 2 spellings of the
// table could otherwise overwrite each other's entries. Errors name a valid
// repository, never a malformed key or a value.
func (c *Config) normalizeDraftCITimeouts(md toml.MetaData) error {
	const table = "draft_ci_timeouts"
	var repos map[string]Duration
	for _, key := range md.Keys() {
		if !strings.EqualFold(key[0], table) {
			continue
		}
		if len(key) == 1 {
			// The decoder ignores a value that is not a table.
			if md.Type(key...) != "Hash" {
				return errors.New(table + " must be a table")
			}
			continue
		}
		repo, err := ghrepo.Normalize(key[1])
		if err != nil {
			return errors.New(table + ` keys must be quoted "owner/name" repositories`)
		}
		if _, ok := repos[repo]; ok {
			return fmt.Errorf("%s has more than one entry for %q", table, repo)
		}
		timeout := c.DraftCITimeouts[key[1]]
		if timeout.Duration < minCITimeout || timeout.Duration > maxDraftCITimeout {
			return fmt.Errorf("%s for %q must be from 5 minutes to 12 hours", table, repo)
		}
		if repos == nil {
			repos = make(map[string]Duration)
		}
		repos[repo] = timeout
	}
	c.DraftCITimeouts = repos
	return nil
}

func (c *Config) ValidateServe() error {
	switch {
	case strings.TrimSpace(c.OwnerLogin) == "":
		return errors.New("owner_login is required")
	case !filepath.IsAbs(c.DataDir):
		return errors.New("data_dir must be an absolute path")
	case strings.TrimSpace(c.Tailnet.Hostname) == "":
		return errors.New("tailnet.hostname is required")
	case strings.TrimSpace(c.Tailnet.StateDir) == "":
		return errors.New("tailnet.state_dir is required")
	}
	if c.stageflowPresent || c.Stageflow != (Stageflow{}) {
		u, err := url.Parse(c.Stageflow.MCPURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
			u.RequestURI() != "/mcp" || u.User != nil || strings.Contains(c.Stageflow.MCPURL, "#") {
			return errors.New("stageflow.mcp_url must be an HTTP or HTTPS URL with a host, path /mcp, and no userinfo, query or fragment")
		}
		if !filepath.IsAbs(c.Stageflow.ProjectRoot) {
			return errors.New("stageflow.project_root must be an absolute path")
		}
		if c.Stageflow.MinFreeGB < 0 || c.Stageflow.MinFreeGB > 1024 {
			return errors.New("stageflow.min_free_gb must be from 0 to 1024")
		}
	}
	return nil
}

func (c *Config) ValidateWebhook() error {
	if !filepath.IsAbs(c.Webhook.Socket) {
		return errors.New("webhook.socket must be an absolute path")
	}
	if !hasAllowlistEntry(c.Webhook.AllowedNodes) && !hasAllowlistEntry(c.Webhook.AllowedTags) {
		return errors.New("webhook.allowed_nodes or webhook.allowed_tags is required")
	}
	for _, app := range c.Apps {
		if app.AppID > 0 && strings.TrimSpace(app.WebhookSecretFile) != "" {
			return nil
		}
	}
	return errors.New("at least one entry in apps must provide app_id and webhook_secret_file")
}

func hasAllowlistEntry(entries []string) bool {
	for _, entry := range entries {
		if strings.TrimSpace(entry) != "" {
			return true
		}
	}
	return false
}

func (c *Config) DBPath() string { return filepath.Join(c.DataDir, "frosty.db") }
