package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	cloudShellBaseURL = "https://cloudshell.googleapis.com/v1/users/me/environments/default"
	pollInterval      = 3 * time.Second
	bootTimeout       = 3 * time.Minute
)

var errUnauthorized = errors.New("unauthorized or expired token")

type Environment struct {
	State       string   `json:"state"`
	SSHUsername string   `json:"sshUsername"`
	SSHHost     string   `json:"sshHost"`
	SSHPort     int      `json:"sshPort"`
	PublicKeys  []string `json:"publicKeys"`
}

type CloudShellClient struct {
	httpClient *http.Client
	proxyURL   *url.URL
}

func NewCloudShellClient(ctx context.Context, proxyURL *url.URL) (*CloudShellClient, error) {
	httpClient, err := newAuthorizedClient(ctx, proxyURL, false)
	if err != nil {
		return nil, err
	}
	return &CloudShellClient{
		httpClient: httpClient,
		proxyURL:   proxyURL,
	}, nil
}

func (c *CloudShellClient) doRequest(ctx context.Context, method, endpoint string, body any) ([]byte, error) {
	respBody, err := c.doOnce(ctx, method, endpoint, body)
	if !errors.Is(err, errUnauthorized) {
		return respBody, err
	}

	newHTTPClient, authErr := newAuthorizedClient(ctx, c.proxyURL, true)
	if authErr != nil {
		return nil, authErr
	}
	c.httpClient = newHTTPClient
	return c.doOnce(ctx, method, endpoint, body)
}

func (c *CloudShellClient) doOnce(ctx context.Context, method, endpoint string, payload any) ([]byte, error) {
	var bodyReader io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		bodyReader = bytes.NewReader(raw)
	}

	req, err := http.NewRequestWithContext(ctx, method, endpoint, bodyReader)
	if err != nil {
		return nil, err
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		errMsg := err.Error()
		if strings.Contains(errMsg, "invalid_grant") ||
			strings.Contains(errMsg, "unauthorized_client") ||
			strings.Contains(errMsg, "Token has been expired") {
			return nil, errUnauthorized
		}
		return nil, err
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	if resp.StatusCode == http.StatusUnauthorized {
		return nil, errUnauthorized
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("API %s %s failed (%d): %s", method, endpoint, resp.StatusCode, strings.TrimSpace(string(respBytes)))
	}
	return respBytes, nil
}

func (c *CloudShellClient) GetEnvironment(ctx context.Context) (*Environment, error) {
	data, err := c.doRequest(ctx, http.MethodGet, cloudShellBaseURL, nil)
	if err != nil {
		return nil, err
	}

	var env Environment
	if err := json.Unmarshal(data, &env); err != nil {
		return nil, fmt.Errorf("failed to decode environment response: %w", err)
	}
	return &env, nil
}

func (c *CloudShellClient) StartEnvironment(ctx context.Context) error {
	_, err := c.doRequest(ctx, http.MethodPost, cloudShellBaseURL+":start", map[string]any{})
	return err
}

func (c *CloudShellClient) AddPublicKey(ctx context.Context, publicKey string) error {
	_, err := c.doRequest(ctx, http.MethodPost, cloudShellBaseURL+":addPublicKey", map[string]string{
		"key": strings.TrimSpace(publicKey),
	})
	return err
}

// EnsureRunning checks the status of Cloud Shell; if it is in a dormant state, it automatically wakes it up and polls until it reaches the RUNNING state.
func (c *CloudShellClient) EnsureRunning(ctx context.Context) (*Environment, error) {
	waitCtx, cancel := context.WithTimeout(ctx, bootTimeout)
	defer cancel()

	log.Println("[gcs] checking Google Cloud Shell status...")
	startSent := false

	for {
		env, err := c.GetEnvironment(waitCtx)
		if err != nil {
			return nil, err
		}

		switch env.State {
		case "RUNNING":
			if env.SSHHost != "" && env.SSHPort > 0 {
				log.Printf("[gcs] Cloud Shell is RUNNING (%s:%d)", env.SSHHost, env.SSHPort)
				return env, nil
			}
			log.Println("[gcs] Cloud Shell is RUNNING, waiting for SSH endpoint...")
		case "SUSPENDED":
			if !startSent {
				log.Println("[gcs] Cloud Shell is SUSPENDED, sending wake-up signal...")
				if err := c.StartEnvironment(waitCtx); err != nil {
					return nil, fmt.Errorf("failed to start Cloud Shell: %w", err)
				}
				startSent = true
			} else {
				log.Println("[gcs] waiting for Cloud Shell to transition from SUSPENDED...")
			}
		case "STARTING", "PENDING":
			log.Printf("[gcs] Cloud Shell is %s, please wait...", env.State)
		default:
			log.Printf("[gcs] Cloud Shell state: %s, waiting...", env.State)
		}

		select {
		case <-waitCtx.Done():
			return nil, fmt.Errorf("timed out waiting for Cloud Shell to start: %w", waitCtx.Err())
		case <-time.After(pollInterval):
		}
	}
}
