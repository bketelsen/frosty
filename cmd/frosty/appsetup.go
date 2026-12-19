package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html/template"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/bketelsen/frosty/internal/config"
	"github.com/bketelsen/frosty/internal/github"
)

type appSetupOptions struct {
	account, name, webhookURL, callbackURL, out string
	org                                         bool
}

var appSetupAccountPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]*$`)

const appSetupOAuthPath = "/github/callback"

func runAppSetup(ctx context.Context, args []string, stdout, _ io.Writer) error {
	var opts appSetupOptions
	fs := flag.NewFlagSet("app-setup", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&opts.account, "account", "", "GitHub user or organization login")
	fs.BoolVar(&opts.org, "org", false, "create an organization-owned app")
	fs.StringVar(&opts.name, "name", "", "GitHub App name")
	fs.StringVar(&opts.webhookURL, "webhook-url", "", "public webhook URL")
	fs.StringVar(&opts.callbackURL, "callback-url", "", "HTTPS dashboard URL ending in "+appSetupOAuthPath+" with no query")
	fs.StringVar(&opts.out, "out", "", "private directory for credentials")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fs.SetOutput(stdout)
			fs.Usage()
			return nil
		}
		return errors.New("invalid options. See frosty app-setup -help")
	}
	if fs.NArg() != 0 {
		return errors.New("unexpected arguments")
	}
	if !appSetupAccountPattern.MatchString(opts.account) || strings.TrimSpace(opts.name) == "" || strings.TrimSpace(opts.out) == "" {
		return errors.New("-account, -name and -out are required. Use a GitHub login for -account")
	}
	if !validAppSetupURL(opts.webhookURL, false) {
		return errors.New("-webhook-url must be HTTP or HTTPS without credentials or a fragment")
	}
	if !validAppSetupURL(opts.callbackURL, true) {
		return errors.New("-callback-url must be the HTTPS dashboard URL ending in " + appSetupOAuthPath + " without credentials, a query, or a fragment")
	}
	var err error
	opts.out, err = filepath.Abs(opts.out)
	if err != nil {
		return errors.New("could not resolve the credential directory")
	}
	if _, err := appSetupDirectoryInfo(opts.out); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	client := github.NewClient(nil, github.Options{UserAgent: "frosty/" + version})
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer ln.Close()
	baseURL := "http://" + ln.Addr().String()
	handler, done, err := newAppSetupHandler(client, opts, baseURL+"/callback", rand.Text(), stdout)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(stdout, "Open %s/ in your browser\n", baseURL); err != nil {
		return errors.New("could not print the browser URL")
	}
	server := &http.Server{
		Handler: handler, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second,
		ErrorLog: log.New(io.Discard, "", 0),
	}
	defer server.Close()
	serveErr := make(chan error, 1)
	go func() { serveErr <- server.Serve(ln) }()
	select {
	case err = <-done:
	case err = <-serveErr:
		return err
	case <-ctx.Done():
		err = ctx.Err()
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	return errors.Join(err, server.Shutdown(shutdownCtx))
}

func validAppSetupURL(raw string, dashboardCallback bool) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || strings.Contains(raw, "#") {
		return false
	}
	if dashboardCallback {
		return u.Scheme == "https" && u.EscapedPath() == appSetupOAuthPath && u.RawQuery == "" && !u.ForceQuery
	}
	return u.Scheme == "http" || u.Scheme == "https"
}

var appSetupPage = template.Must(template.New("app-setup").Parse(`<!doctype html>
<html lang="en">
<head><meta charset="utf-8"><title>Create Frosty GitHub App</title></head>
<body>
<form id="app-manifest" action="{{.Action}}" method="post">
  <input type="hidden" name="manifest" value="{{.Manifest}}">
  <button type="submit">Continue to GitHub</button>
</form>
<script nonce="{{.Nonce}}">document.getElementById('app-manifest').submit();</script>
</body>
</html>`))

func newAppSetupHandler(client *github.Client, opts appSetupOptions, redirectURL, state string, stdout io.Writer) (http.Handler, <-chan error, error) {
	redirect, err := url.Parse(redirectURL)
	if err != nil || redirect.Host == "" {
		return nil, nil, errors.New("invalid local manifest callback URL")
	}
	action, err := client.ManifestCreateURL(opts.account, state, opts.org)
	if err != nil {
		return nil, nil, err
	}
	manifest, err := json.Marshal(github.Manifest(opts.name, opts.webhookURL, redirectURL, opts.callbackURL))
	if err != nil {
		return nil, nil, errors.New("could not encode the app manifest")
	}
	done := make(chan error, 1)
	var started atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		nonce := rand.Text()
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; base-uri 'none'; script-src 'nonce-"+nonce+"'")
		data := struct{ Action, Manifest, Nonce string }{action, string(manifest), nonce}
		_ = appSetupPage.Execute(w, data)
	})
	mux.HandleFunc("GET /callback", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Referrer-Policy", "no-referrer")
		query, err := url.ParseQuery(r.URL.RawQuery)
		if r.Method != http.MethodGet || err != nil || len(query["state"]) != 1 || len(query["code"]) != 1 ||
			subtle.ConstantTimeCompare([]byte(query.Get("state")), []byte(state)) != 1 ||
			strings.TrimSpace(query.Get("code")) == "" || !started.CompareAndSwap(false, true) {
			http.Error(w, "Invalid or already used GitHub App callback.", http.StatusBadRequest)
			return
		}
		// Finish writing the credentials even if the browser closes after GitHub consumes the code.
		err = completeAppSetup(context.WithoutCancel(r.Context()), client, opts, query.Get("code"), stdout)
		if err != nil {
			http.Error(w, "GitHub App setup failed. Check the terminal.", http.StatusInternalServerError)
		} else {
			_, _ = io.WriteString(w, "GitHub App credentials saved. Return to the terminal for configuration and installation.\n")
		}
		done <- err
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Host != redirect.Host {
			http.Error(w, "Invalid setup host.", http.StatusBadRequest)
			return
		}
		mux.ServeHTTP(w, r)
	}), done, nil
}

func completeAppSetup(ctx context.Context, client *github.Client, opts appSetupOptions, code string, stdout io.Writer) (err error) {
	result, err := client.ConvertManifest(ctx, code)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = fmt.Errorf("%w. GitHub App %s (ID %d) was created. Check credentials in %s and delete the App on GitHub if unwanted", err, result.Slug, result.ID, opts.out)
		}
	}()
	app := config.App{
		Name: opts.name, Account: opts.account, AppID: result.ID, ClientID: result.ClientID,
		PrivateKeyFile:    filepath.Join(opts.out, result.Slug+".private-key.pem"),
		ClientSecretFile:  filepath.Join(opts.out, result.Slug+".client-secret"),
		WebhookSecretFile: filepath.Join(opts.out, result.Slug+".webhook-secret"),
	}
	if err := writeAppCredentials(opts.out, app, result); err != nil {
		return err
	}
	if err := client.ValidateManifestResult(result); err != nil {
		return err
	}
	if !strings.EqualFold(result.Owner, opts.account) {
		return errors.New("GitHub App owner does not match -account")
	}
	block := struct {
		Apps []config.App `toml:"apps"`
	}{Apps: []config.App{app}}
	if err := toml.NewEncoder(stdout).Encode(block); err != nil {
		return errors.New("credentials saved, but could not print app configuration")
	}
	if _, err := fmt.Fprintf(stdout, "\nInstall the app at %s/installations/new\n", result.HTMLURL); err != nil {
		return errors.New("credentials saved, but could not print app installation URL")
	}
	return nil
}

func appSetupDirectoryInfo(dir string) (os.FileInfo, error) {
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, os.ErrNotExist
	}
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return nil, errors.New("credential destination must be a directory with mode 0700")
	}
	return info, nil
}

func writeAppCredentials(dir string, app config.App, result github.ManifestResult) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return errors.New("could not create the credential directory")
	}
	before, err := appSetupDirectoryInfo(dir)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return errors.New("could not open the credential directory")
	}
	defer root.Close()
	after, err := root.Stat(".")
	if err != nil || !os.SameFile(before, after) || after.Mode().Perm() != 0700 {
		return errors.New("credential directory changed while opening it")
	}
	files := []struct{ name, contents string }{
		{filepath.Base(app.PrivateKeyFile), result.PEM},
		{filepath.Base(app.ClientSecretFile), result.ClientSecret},
		{filepath.Base(app.WebhookSecretFile), result.WebhookSecret},
	}
	// Each credential is returned only once. Preserve successful writes and
	// attempt the remaining files even when one of them already exists.
	var failures []error
	for _, file := range files {
		if err := writeAppCredential(root, file.name, file.contents); err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", file.name, err))
		}
	}
	return errors.Join(failures...)
}

func writeAppCredential(root *os.Root, name, contents string) error {
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if errors.Is(err, os.ErrExist) {
		return errors.New("refusing to overwrite an existing credential file")
	}
	if err != nil {
		return errors.New("could not create a credential file")
	}

	if err := f.Chmod(0600); err != nil {
		_ = f.Close()
		return errors.New("could not set credential file permissions")
	}
	_, writeErr := f.WriteString(contents)
	closeErr := f.Close()
	if writeErr != nil || closeErr != nil {
		return errors.New("could not write a credential file")
	}
	return nil
}
