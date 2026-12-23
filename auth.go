package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

// Built-in OAuth credentials for desktop applications, as provided by the gcloud SDK (used only as a fallback when no local gcs_credentials.json file is found).
// These can also be overridden at compile time using -ldflags "-X main.defaultClientID=... -X main.defaultClientSecret=...".
var (
	defaultClientID     = "32555940559.apps.googleusercontent.com"
	defaultClientSecret = "ZmssLNjJy2998hD4CTg2ejr2"
)

const (
	oauthScope          = "https://www.googleapis.com/auth/cloud-platform"
	oauthRequestTimeout = 30 * time.Second
	oauthBrowserTimeout = 3 * time.Minute
)

type persistingTokenSource struct {
	mu       sync.Mutex
	filePath string
	base     oauth2.TokenSource
	lastTok  *oauth2.Token
}

func (p *persistingTokenSource) Token() (*oauth2.Token, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	tok, err := p.base.Token()
	if err != nil {
		return nil, err
	}

	if p.lastTok == nil || tok.AccessToken != p.lastTok.AccessToken || tok.RefreshToken != p.lastTok.RefreshToken {
		if saveErr := saveToken(p.filePath, tok); saveErr != nil {
			log.Printf("[auth] warning: failed to persist refreshed token: %v", saveErr)
		}
		p.lastTok = tok
	}
	return tok, nil
}

// loadOAuthConfig attempts to load a local gcs_credentials.json file first;
// if the file does not exist, it automatically falls back to the built-in public OAuth credentials.
func loadOAuthConfig() (*oauth2.Config, error) {
	credFile, err := credentialsPath()
	if err != nil {
		return nil, err
	}

	credBytes, err := os.ReadFile(credFile)
	if err == nil {
		cfg, parseErr := google.ConfigFromJSON(credBytes, oauthScope)
		if parseErr != nil {
			return nil, fmt.Errorf("invalid OAuth credentials JSON (%s): %w", credFile, parseErr)
		}
		return cfg, nil
	}

	// Fall back only if the file does not exist; if the user has explicitly set GCS_CREDENTIALS_FILE but the file cannot be read, throw an error immediately.
	if !errors.Is(err, os.ErrNotExist) || os.Getenv(envCredentialsFile) != "" {
		return nil, fmt.Errorf("cannot read %s: %w", credFile, err)
	}

	if defaultClientID == "" || defaultClientSecret == "" {
		return nil, fmt.Errorf("credentials file %s not found and no built-in OAuth client configured", credFile)
	}

	return &oauth2.Config{
		ClientID:     defaultClientID,
		ClientSecret: defaultClientSecret,
		Endpoint:     google.Endpoint,
		Scopes:       []string{oauthScope},
	}, nil
}

func newAuthorizedClient(authCtx context.Context, proxyURL *url.URL, forceReauth bool) (*http.Client, error) {
	oauthCfg, err := loadOAuthConfig()
	if err != nil {
		return nil, err
	}

	tokFile, err := tokenPath()
	if err != nil {
		return nil, err
	}

	var tok *oauth2.Token
	if !forceReauth {
		tok, err = loadToken(tokFile)
	}

	if forceReauth || err != nil {
		if forceReauth {
			_ = os.Remove(tokFile)
			log.Println("[auth] token expired or revoked, starting re-authorization...")
		} else {
			log.Println("[auth] local token not found, starting browser authorization...")
		}

		tok, err = acquireTokenFromWeb(authCtx, oauthCfg, proxyURL)
		if err != nil {
			return nil, fmt.Errorf("OAuth authorization failed: %w", err)
		}
		if saveErr := saveToken(tokFile, tok); saveErr != nil {
			log.Printf("[auth] warning: failed to save token: %v", saveErr)
		}
	}

	baseHTTPClient := newHTTPClient(proxyURL, oauthRequestTimeout)
	baseCtx := context.WithValue(context.Background(), oauth2.HTTPClient, baseHTTPClient)

	baseSource := oauthCfg.TokenSource(baseCtx, tok)
	wrappedSource := &persistingTokenSource{
		filePath: tokFile,
		base:     baseSource,
		lastTok:  tok,
	}

	client := oauth2.NewClient(baseCtx, wrappedSource)
	client.Timeout = oauthRequestTimeout
	return client, nil
}

func loadToken(filePath string) (*oauth2.Token, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var tok oauth2.Token
	if err := json.NewDecoder(f).Decode(&tok); err != nil {
		return nil, err
	}
	return &tok, nil
}

func saveToken(filePath string, tok *oauth2.Token) error {
	dir := filepath.Dir(filePath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}

	tmpFile, err := os.CreateTemp(dir, ".gcs_token_*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmpFile.Chmod(0o600); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if err := json.NewEncoder(tmpFile).Encode(tok); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if err := tmpFile.Close(); err != nil {
		return err
	}

	if err := os.Rename(tmpPath, filePath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func generateOAuthState() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func acquireTokenFromWeb(ctx context.Context, cfg *oauth2.Config, proxyURL *url.URL) (*oauth2.Token, error) {
	state, err := generateOAuthState()
	if err != nil {
		return nil, fmt.Errorf("failed to generate OAuth state: %w", err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("failed to listen on loopback port: %w", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port

	cfg.RedirectURL = fmt.Sprintf("http://localhost:%d/", port)
	authURL := cfg.AuthCodeURL(
		state,
		oauth2.AccessTypeOffline,
		oauth2.ApprovalForce,
	)

	codeCh := make(chan string, 1)
	errCh := make(chan error, 1)

	mux := http.NewServeMux()
	srv := &http.Server{Handler: mux}

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		query := r.URL.Query()
		if authErr := query.Get("error"); authErr != "" {
			http.Error(w, "Authorization denied: "+authErr, http.StatusForbidden)
			select {
			case errCh <- fmt.Errorf("authorization denied by user: %s", authErr):
			default:
			}
			return
		}
		if query.Get("state") != state {
			http.Error(w, "Invalid OAuth state.", http.StatusBadRequest)
			return
		}
		code := query.Get("code")
		if code == "" {
			http.Error(w, "Missing authorization code.", http.StatusBadRequest)
			return
		}
		_, _ = fmt.Fprint(w, "Authorization succeeded. You may close this tab and return to the terminal.")
		select {
		case codeCh <- code:
		default:
		}
	})

	go func() {
		if serveErr := srv.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			select {
			case errCh <- serveErr:
			default:
			}
		}
	}()
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()

	if err := openBrowser(authURL); err != nil {
		log.Printf("[auth] could not open browser automatically, please open this URL manually:\n%s", authURL)
	} else {
		log.Println("[auth] waiting for authorization in browser...")
	}

	waitCtx, cancel := context.WithTimeout(ctx, oauthBrowserTimeout)
	defer cancel()

	select {
	case code := <-codeCh:
		exchangeCtx := context.WithValue(waitCtx, oauth2.HTTPClient, newHTTPClient(proxyURL, oauthRequestTimeout))
		return cfg.Exchange(exchangeCtx, code)
	case cbErr := <-errCh:
		return nil, fmt.Errorf("local callback server error: %w", cbErr)
	case <-waitCtx.Done():
		return nil, fmt.Errorf("authorization timed out or canceled: %w", waitCtx.Err())
	}
}

func openBrowser(rawURL string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", rawURL)
	case "darwin":
		cmd = exec.Command("open", rawURL)
	default:
		cmd = exec.Command("xdg-open", rawURL)
	}
	return cmd.Start()
}
