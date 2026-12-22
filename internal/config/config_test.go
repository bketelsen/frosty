package config

import (
	"maps"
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

func TestLoadDraftCITimeouts(t *testing.T) {
	c, err := loadText(t, minimal)
	if err != nil || c.DraftCITimeouts != nil {
		t.Fatalf("default overrides = %v, %v", c, err)
	}
	for name, text := range map[string]string{
		"table":        "[draft_ci_timeouts]\n\"Example-Org/Images\" = \"3h30m\"\n\"example-org/a.b\" = \"5m\"\n\"example-org/c\" = \"12h\"",
		"inline table": "draft_ci_timeouts = { \"Example-Org/Images\" = \"3h30m\", \"example-org/a.b\" = \"5m\", \"example-org/c\" = \"12h\" }",
		"dotted keys":  "draft_ci_timeouts.\"Example-Org/Images\" = \"3h30m\"\ndraft_ci_timeouts.'example-org/a.b' = \"5m\"\ndraft_ci_timeouts.\"example-org/c\" = \"12h\"",
	} {
		c, err := loadText(t, minimal+text)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		want := map[string]Duration{"example-org/images": {210 * time.Minute}, "example-org/a.b": {5 * time.Minute}, "example-org/c": {12 * time.Hour}}
		if !maps.Equal(c.DraftCITimeouts, want) || c.Limits.CITimeout.Duration != 45*time.Minute {
			t.Errorf("%s: overrides = %v, limits = %+v", name, c.DraftCITimeouts, c.Limits)
		}
	}
}

func TestLoadRejectsBadDraftCITimeouts(t *testing.T) {
	const table = "[draft_ci_timeouts]\n"
	const private = "private-fixture"
	for name, tc := range map[string]struct{ text, want string }{
		"below minimum":                    {table + `"o/r" = "4m59s"`, `"o/r" must be from`},
		"above maximum":                    {table + `"o/r" = "12h0m1s"`, `"o/r" must be from`},
		"zero":                             {table + `"o/r" = "0s"`, `"o/r" must be from`},
		"negative":                         {table + `"o/r" = "-3h"`, `"o/r" must be from`},
		"overflow":                         {table + `"o/r" = "9999999999h"`, "draft_ci_timeouts"},
		"not a duration":                   {table + `"o/r" = "` + private + `"`, "draft_ci_timeouts"},
		"number":                           {table + `"o/r" = 90`, "draft_ci_timeouts"},
		"not a table":                      {"draft_ci_timeouts = \"" + private + `"`, "must be a table"},
		"array of tables":                  {"[[draft_ci_timeouts]]\n\"o/r\" = \"3h\"", "must be a table"},
		"nested table":                     {table + "\"o/r\" = { Duration = \"" + private + "\" }", "invalid configuration value"},
		"no owner":                         {table + private + ` = "3h"`, `"owner/name"`},
		"URL":                              {table + `"https://` + private + `@github.com/o/r" = "3h"`, `"owner/name"`},
		"spaces":                           {table + `" o/r" = "3h"`, `"owner/name"`},
		"extra segment":                    {table + `"o/r/` + private + `" = "3h"`, `"owner/name"`},
		"empty key":                        {table + `"" = "3h"`, "draft_ci_timeouts"},
		"exact duplicate":                  {table + "\"o/r\" = \"3h\"\n\"o/r\" = \"3h\"", "draft_ci_timeouts"},
		"case duplicate":                   {table + "\"o/r\" = \"3h\"\n\"O/R\" = \"3h\"", `more than one entry for "o/r"`},
		"duplicate across table spellings": {table + "\"o/r\" = \"3h\"\n[Draft_CI_Timeouts]\n\"o/r\" = \"4h\"", `more than one entry for "o/r"`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := loadText(t, minimal+tc.text)
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), private) {
				t.Errorf("error = %v, want %q", err, tc.want)
			}
		})
	}
}

// A key an operator pasted in the wrong place can hold a credential. The TOML
// decoder reports keys, sometimes without their table, before Load validates
// them.
func TestLoadDoesNotEchoUnexpectedKeys(t *testing.T) {
	const private = "privatefixture"
	const table = "[draft_ci_timeouts]\n"
	for shape, key := range map[string]string{
		"URL":         `"https://` + private + `@example.com/o/r"`,
		"dotted name": `"` + private + `.example"`,
		"literal":     `'` + private + `'`,
		"bare":        private,
	} {
		for name, tc := range map[string]struct{ text, want string }{
			"invalid duration":              {table + key + ` = "3x"`, `:4: invalid TOML near "draft_ci_timeouts"`},
			"unterminated value":            {table + key + ` = "3h`, `:4: invalid TOML near "draft_ci_timeouts"`},
			"missing value":                 {table + key + " =\n", `:4: invalid TOML near "draft_ci_timeouts"`},
			"missing equals":                {table + key + "\n", `:4: invalid TOML`},
			"exact duplicate":               {table + key + " = \"3h\"\n" + key + ` = "4h"`, `:5: invalid TOML near "draft_ci_timeouts"`},
			"inline invalid duration":       {"draft_ci_timeouts = { " + key + ` = "3x" }`, `:3: invalid TOML near "draft_ci_timeouts"`},
			"inline duplicate":              {"draft_ci_timeouts = { " + key + ` = "3h", ` + key + ` = "3h" }`, `:3: invalid TOML near "draft_ci_timeouts"`},
			"dotted invalid duration":       {"draft_ci_timeouts." + key + ` = "3x"`, `:3: invalid TOML near "draft_ci_timeouts"`},
			"dotted duplicate":              {"draft_ci_timeouts." + key + " = \"3h\"\ndraft_ci_timeouts." + key + ` = "3h"`, `:4: invalid TOML`},
			"dotted below a value":          {"draft_ci_timeouts = \"3h\"\ndraft_ci_timeouts." + key + ` = "3h"`, `:4: invalid TOML`},
			"dotted below an entry":         {"draft_ci_timeouts." + key + " = \"3h\"\ndraft_ci_timeouts." + key + "." + key + ` = "3h"`, `:4: invalid TOML`},
			"header below a value":          {"draft_ci_timeouts = \"3h\"\n[draft_ci_timeouts." + key + "]", `:4: invalid TOML`},
			"duplicate header":              {"[draft_ci_timeouts." + key + "]\n[draft_ci_timeouts." + key + "]", `:4: invalid TOML`},
			"other table spelling":          {"[Draft_CI_Timeouts]\n" + key + ` = "3x"`, `:4: invalid TOML near "Draft_CI_Timeouts"`},
			"inline array child":            {"draft_ci_timeouts = [{ " + key + ` = "3h" }]`, "draft_ci_timeouts must be a table"},
			"array of tables child":         {"[[draft_ci_timeouts]]\n" + key + ` = "3h"`, "draft_ci_timeouts must be a table"},
			"nested child":                  {table + key + " = { " + key + ` = "3h" }`, "invalid configuration value"},
			"misspelled table":              {"[draft_ci_timeout]\n" + key + ` = "3h"`, "unknown key draft_ci_timeout"},
			"misspelled table, dotted":      {"draft_ci_timeout." + key + ` = "3h"`, "unknown key draft_ci_timeout"},
			"misspelled table, broken TOML": {"[draft_ci_timeout]\n" + key + ` = "3h`, ":4: invalid TOML"},
			"wrong parent, dotted":          {"limits.draft_ci_timeouts." + key + ` = "3h"`, "unknown key limits.draft_ci_timeouts"},
		} {
			t.Run(name+"/"+shape, func(t *testing.T) {
				_, err := loadText(t, minimal+tc.text)
				if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), private) {
					t.Errorf("error = %v, want %q", err, tc.want)
				}
			})
		}
	}
}

func TestLoadNamesSettingsInErrors(t *testing.T) {
	for text, want := range map[string]string{
		"[limits]\nci_timeout = \"3x\"":                       `:4: invalid TOML near "limits.ci_timeout"`,
		"limits.ci_timeout = \"3x\"":                          `:3: invalid TOML near "limits.ci_timeout"`,
		"[limits]\nmax_tasks = oops":                          `:4: invalid TOML near "limits.max_tasks"`,
		"[[apps]]\nname = \"a\"\nname = \"b\"":                `:5: invalid TOML near "apps.name"`,
		"[limits]\nmax_task = 8":                              "unknown key limits.max_task",
		"max-tasks = 8":                                       "unknown key max-tasks",
		"[[apps]]\nnmae = \"a\"":                              "unknown key apps.nmae",
		"[github]\n\"user login\" = \"a\"":                    "unknown key in github",
		"\"user login\" = \"a\"":                              "unknown key",
		"[stageflow.limits]\nmax_tasks = 1":                   "unknown key stageflow.limits",
		"[draft_ci_timeouts]\n\"o/r\" = \"3h\"\n[limit]\nx=1": "unknown key limit",
	} {
		if _, err := loadText(t, minimal+text); err == nil || !strings.HasSuffix(err.Error(), want) {
			t.Errorf("%q: error = %v, want suffix %q", text, err, want)
		}
	}
}
