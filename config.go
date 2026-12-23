package main

import (
	"fmt"
	"os"
	"path/filepath"
)

const (
	credentialsFileName = "gcs_credentials.json"
	tokenFileName       = "gcs_token.json"

	envCredentialsFile = "GCS_CREDENTIALS_FILE"
	envTokenFile       = "GCS_TOKEN_FILE"
	envProxy           = "GCS_PROXY"
)

func ensureSSHDir() (string, error) {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("failed to resolve home directory: %w", err)
	}

	sshDir := filepath.Join(homeDir, ".ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		return "", fmt.Errorf("failed to create .ssh directory: %w", err)
	}
	return sshDir, nil
}

func credentialsPath() (string, error) {
	if custom := os.Getenv(envCredentialsFile); custom != "" {
		return custom, nil
	}
	dir, err := ensureSSHDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, credentialsFileName), nil
}

func tokenPath() (string, error) {
	if custom := os.Getenv(envTokenFile); custom != "" {
		return custom, nil
	}
	dir, err := ensureSSHDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, tokenFileName), nil
}
