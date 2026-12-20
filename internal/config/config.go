package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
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
			return nil, fmt.Errorf("%s:%d: invalid TOML near %q", path, parseErr.Position.Line, parseErr.LastKey)
		}
		return nil, fmt.Errorf("%s: invalid configuration value", path)
	}
	if keys := md.Undecoded(); len(keys) > 0 {
		return nil, fmt.Errorf("%s: unknown key %s", path, keys[0])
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
	case c.Limits.CITimeout.Duration < 5*time.Minute:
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
