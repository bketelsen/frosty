package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const minimal = "owner_login = \"brian@example\"\ndata_dir = \"/var/lib/frosty\"\n"

func loadText(t *testing.T, text string) (*Config, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	return Load(path)
}

func TestLoadAppliesDefaults(t *testing.T) {
	c, err := loadText(t, minimal)
	if err != nil {
		t.Fatal(err)
	}
	if c.Tailnet.Hostname != "frosty" || c.Tailnet.StateDir != "/var/lib/frosty/tsnet" ||
		c.Limits.MaxTasks != 4 || c.Limits.MaxTasksPerRepo != 2 || c.Limits.Budget != 4 ||
		c.Limits.CITimeout.Duration != 45*time.Minute || c.Webhook.Hostname != "frosty-hooks" || c.Webhook.Socket != "/run/frosty/events.sock" {
		t.Errorf("defaults = %+v", c)
	}
}

func TestLoadRejectsUnknownKeys(t *testing.T) {
	if _, err := loadText(t, minimal+"[limits]\nmax_task = 8"); err == nil || !strings.Contains(err.Error(), "limits.max_task") {
		t.Fatalf("error = %v", err)
	}
}

func TestLoadRejectsBadLimits(t *testing.T) {
	for input, key := range map[string]string{
		"max_tasks = 0":                         "max_tasks",
		"max_tasks = 2\nmax_tasks_per_repo = 3": "max_tasks_per_repo",
		"max_tasks_per_repo = 0":                "max_tasks_per_repo",
		"budget = -1":                           "budget",
		"budget = 11":                           "budget",
		"ci_timeout = \"0s\"":                   "ci_timeout",
	} {
		if _, err := loadText(t, minimal+"[limits]\n"+input); err == nil || !strings.Contains(err.Error(), key) {
			t.Errorf("%s: error = %v", input, err)
		}
	}
}

func TestLoadRejectsDuplicateAppNames(t *testing.T) {
	if _, err := loadText(t, minimal+strings.Repeat("[[apps]]\nname = \"frostyard\"\n", 2)); err == nil {
		t.Fatal("accepted duplicate app names")
	}
}

func TestValidateServe(t *testing.T) {
	for input, key := range map[string]string{
		`data_dir = "/var/lib/frosty"`:                             "owner_login",
		"owner_login = \"brian@example\"\ndata_dir = \"relative\"": "data_dir",
		minimal: "",
	} {
		c, err := loadText(t, input)
		if err != nil {
			t.Fatal(err)
		}
		err = c.ValidateServe()
		if key == "" && err != nil || key != "" && (err == nil || !strings.Contains(err.Error(), key)) {
			t.Errorf("%q: error = %v", input, err)
		}
	}
}

func TestReadSecretUsesCredentialsDirectory(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CREDENTIALS_DIRECTORY", dir)
	abs := filepath.Join(t.TempDir(), "other")
	for name, value := range map[string]string{"webhook-frostyard": "s3cret", abs: "fixture"} {
		path := name
		if !filepath.IsAbs(path) {
			path = filepath.Join(dir, name)
		}
		if err := os.WriteFile(path, []byte(value+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if got, err := ReadSecret(name); err != nil || got != value {
			t.Errorf("%s: unexpected value or error %v", name, err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "empty"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadSecret("empty"); err == nil {
		t.Error("accepted empty secret")
	}
	if _, err := ReadSecret("missing"); err == nil || !strings.Contains(err.Error(), filepath.Join(dir, "missing")) || strings.Contains(err.Error(), "s3cret") {
		t.Errorf("missing file error = %v", err)
	}
}

func TestExampleConfigLoads(t *testing.T) {
	c, err := Load("../../docs/frosty.example.toml")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.ValidateServe(); err != nil {
		t.Fatal(err)
	}
}

func TestLoadDoesNotEchoInvalidValues(t *testing.T) {
	if _, err := loadText(t, minimal+"[limits]\nci_timeout = \"private-fixture\""); err == nil || strings.Contains(err.Error(), "private-fixture") {
		t.Error("invalid value accepted or disclosed")
	}
}

func TestValidateServeStageflow(t *testing.T) {
	for input, key := range map[string]string{
		"":                 "mcp_url",
		"mcp_url = '/mcp'": "mcp_url",
		"mcp_url = 'http://localhost/mcp'\nproject_root = 'relative'":  "project_root",
		"mcp_url = 'http://localhost/mcp'\nproject_root = '/projects'": "",
	} {
		c, err := loadText(t, minimal+"[stageflow]\n"+input)
		if err != nil {
			t.Fatal(err)
		}
		err = c.ValidateServe()
		if key == "" && err != nil || key != "" && (err == nil || !strings.Contains(err.Error(), key)) {
			t.Errorf("%q: %v", input, err)
		}
	}
}

func TestValidateServeStageflowMCPURL(t *testing.T) {
	c, err := loadText(t, minimal+"[stageflow]\nproject_root = '/projects'")
	if err != nil {
		t.Fatal(err)
	}
	for _, endpoint := range []string{
		"http://localhost/mcp", "https://stage.example:8443/mcp", "http://[::1]:8080/mcp",
	} {
		c.Stageflow.MCPURL = endpoint
		if err := c.ValidateServe(); err != nil {
			t.Errorf("%q: %v", endpoint, err)
		}
	}
	for _, endpoint := range []string{
		"http://[bad/mcp", "ftp://stage.example/mcp", "https:///mcp", "http://:8080/mcp",
		"http://host", "http://host/mcp/", "http://host/other", "http://host/%6dcp",
		"http://host/mcp?toolsets=all", "http://host/mcp?", "http://host/mcp#frag", "http://host/mcp#",
		"http://user@host/mcp", "https://user:password@host/mcp",
	} {
		c.Stageflow.MCPURL = endpoint
		if err := c.ValidateServe(); err == nil || !strings.Contains(err.Error(), "stageflow.mcp_url") {
			t.Errorf("%q: %v", endpoint, err)
		}
	}
}

func TestLoadConfigGitHubDefaults(t *testing.T) {
	c, err := loadText(t, minimal)
	if err != nil {
		t.Fatal(err)
	}
	if c.GitHub.APIURL != "https://api.github.com" || c.GitHub.WebURL != "https://github.com" {
		t.Errorf("GitHub defaults = %+v", c.GitHub)
	}

	const settings = `
[github]
user_login = "example-user"
api_url = "https://api.example.invalid"
web_url = "https://github.example.invalid"

[[apps]]
name = "example"
account = "example-org"
`
	c, err = loadText(t, minimal+settings)
	if err != nil {
		t.Fatal(err)
	}
	if c.GitHub.UserLogin != "example-user" || c.GitHub.APIURL != "https://api.example.invalid" ||
		c.GitHub.WebURL != "https://github.example.invalid" || c.Apps[0].Account != "example-org" {
		t.Error("custom GitHub settings did not load")
	}
}

func TestValidateWebhook(t *testing.T) {
	app := App{AppID: 42, WebhookSecretFile: "fixture-secret-file"}
	for _, tc := range []struct {
		name    string
		apps    []App
		webhook Webhook
		want    string
	}{
		{"no apps", nil, Webhook{Socket: "/run/frosty/hooks.sock", AllowedNodes: []string{"example-node"}}, "apps"},
		{"no app with both fields", []App{{AppID: 42}, {WebhookSecretFile: "fixture-secret-file"}}, Webhook{
			Socket: "/run/frosty/hooks.sock", AllowedNodes: []string{"example-node"},
		}, "apps"},
		{"relative socket", []App{app}, Webhook{Socket: "hooks.sock", AllowedNodes: []string{"example-node"}}, "webhook.socket"},
		{"empty allowlist", []App{app}, Webhook{Socket: "/run/frosty/hooks.sock"}, "allowed_nodes"},
		{"nodes allowed", []App{{}, app}, Webhook{Socket: "/run/frosty/hooks.sock", AllowedNodes: []string{"example-node"}}, ""},
		{"tags allowed", []App{app}, Webhook{Socket: "/run/frosty/hooks.sock", AllowedTags: []string{"tag:example"}}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := Config{Apps: tc.apps, Webhook: tc.webhook}
			err := c.ValidateWebhook()
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("ValidateWebhook error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestLoadCITimeoutMinimum(t *testing.T) {
	if _, err := loadText(t, minimal+"[limits]\nci_timeout = \"4m59s\""); err == nil || !strings.Contains(err.Error(), "limits.ci_timeout") {
		t.Errorf("expected minimum timeout error, got %v", err)
	}
	if _, err := loadText(t, minimal+"[limits]\nci_timeout = \"5m\""); err != nil {
		t.Errorf("minimum timeout failed: %v", err)
	}
}
