package github

import (
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/bketelsen/frosty/internal/config"
	"github.com/golang-jwt/jwt/v5"
)

type App struct {
	Name, Account, ClientID string
	AppID                   int64

	key          *rsa.PrivateKey
	clientSecret string
}

func (App) String() string                 { return "[redacted]" }
func (App) GoString() string               { return "[redacted]" }
func (App) Format(state fmt.State, _ rune) { writeRedacted(state) }

func NewApp(name, account, clientID string, appID int64, key *rsa.PrivateKey, clientSecret string) *App {
	return &App{Name: name, Account: account, ClientID: clientID, AppID: appID, key: key, clientSecret: clientSecret}
}

func LoadApps(apps []config.App) ([]*App, error) {
	loaded := make([]*App, 0, len(apps))
	for _, app := range apps {
		keyPEM, err := readPrivateKey(app.PrivateKeyFile)
		if err != nil {
			return nil, fmt.Errorf("github: app %q: private_key_file: %w", app.Name, err)
		}
		key, err := parseRSAKey(keyPEM)
		if err != nil {
			return nil, fmt.Errorf("github: app %q: private_key_file must contain a PKCS#1 or PKCS#8 RSA private key", app.Name)
		}
		secret, err := config.ReadSecret(app.ClientSecretFile)
		if err != nil {
			return nil, fmt.Errorf("github: app %q: could not read client_secret_file", app.Name)
		}
		loaded = append(loaded, NewApp(app.Name, app.Account, app.ClientID, app.AppID, key, secret))
	}
	return loaded, nil
}

func readPrivateKey(name string) (string, error) {
	f, err := config.OpenSecret(name)
	if err != nil {
		return "", errors.New("could not open private key")
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", errors.New("could not stat private key")
	}
	if config.IsCredential(name) {
		if info.Mode()&0007 != 0 {
			return "", fmt.Errorf("%q must not be readable by others", f.Name())
		}
	} else if info.Mode()&0077 != 0 {
		return "", fmt.Errorf("%q must not be readable by group or others (use mode 0600 or 0400)", f.Name())
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return "", errors.New("could not read private key")
	}
	return strings.TrimSpace(string(data)), nil
}

func parseRSAKey(value string) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode([]byte(value))
	if block != nil {
		switch block.Type {
		case "RSA PRIVATE KEY":
			return x509.ParsePKCS1PrivateKey(block.Bytes)
		case "PRIVATE KEY":
			key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
			if rsaKey, ok := key.(*rsa.PrivateKey); err == nil && ok {
				return rsaKey, nil
			}
		}
	}
	return nil, errors.New("github: invalid RSA private key")
}

func (c *Client) AppJWT(app *App) (string, error) {
	if app == nil || app.key == nil {
		return "", errors.New("github: app requires an RSA private key")
	}
	issuer := app.ClientID
	if issuer == "" {
		if app.AppID <= 0 {
			return "", errors.New("github: app requires a client ID or app ID")
		}
		issuer = strconv.FormatInt(app.AppID, 10)
	}
	now := c.now()
	claims := jwt.RegisteredClaims{
		Issuer:    issuer,
		IssuedAt:  jwt.NewNumericDate(now.Add(-time.Minute)),
		ExpiresAt: jwt.NewNumericDate(now.Add(9 * time.Minute)),
	}
	value, err := jwt.NewWithClaims(jwt.SigningMethodRS256, claims).SignedString(app.key)
	if err != nil {
		return "", errors.New("github: could not sign app JWT")
	}
	return value, nil
}
