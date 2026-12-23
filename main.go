package main

import (
	"context"
	"fmt"
	"log"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
)

// The version can be injected during build/release using `-ldflags "-X main.version=v1.0.0"`.
var version = "dev"

func main() {
	log.SetOutput(os.Stderr)
	log.SetFlags(log.Ltime)

	proxyFlag, args, err := extractProxyFlag(os.Args[1:])
	if err != nil {
		log.Fatalf("[gcs] error: %v", err)
	}

	if len(args) < 1 {
		printUsage()
		os.Exit(1)
	}

	if args[0] == "version" || args[0] == "-v" || args[0] == "--version" {
		fmt.Printf("gcs %s\n", version)
		return
	}

	if args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		printUsage()
		return
	}

	proxyURL, err := resolveProxyURL(proxyFlag)
	if err != nil {
		log.Fatalf("[gcs] error: %v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	switch args[0] {
	case "tunnel":
		err = runTunnel(ctx, proxyURL)
	case "ssh":
		err = runDirectSSH(ctx, proxyURL, args[1:])
	case "status", "state":
		err = runStatus(ctx, proxyURL)
	case "start":
		err = runStart(ctx, proxyURL)
	case "add-key", "addPublicKey":
		if len(args) < 2 {
			printUsage()
			os.Exit(1)
		}
		err = runAddKey(ctx, proxyURL, args[1])
	default:
		printUsage()
		os.Exit(1)
	}

	if err != nil {
		log.Fatalf("[gcs] error: %v", err)
	}
}

// `extractProxyFlag` extracts `--proxy <url>` or `--proxy=<url>` from the list of arguments (parsing stops upon encountering "--").
func extractProxyFlag(args []string) (string, []string, error) {
	var proxyFlag string
	remaining := make([]string, 0, len(args))

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			remaining = append(remaining, args[i:]...)
			break
		}
		if arg == "--proxy" || arg == "-proxy" {
			if i+1 >= len(args) {
				return "", nil, fmt.Errorf("missing value for %s", arg)
			}
			proxyFlag = args[i+1]
			i++
			continue
		}
		if val, ok := strings.CutPrefix(arg, "--proxy="); ok {
			proxyFlag = val
			continue
		}
		if val, ok := strings.CutPrefix(arg, "-proxy="); ok {
			proxyFlag = val
			continue
		}
		remaining = append(remaining, arg)
	}
	return proxyFlag, remaining, nil
}

func runStatus(ctx context.Context, proxyURL *url.URL) error {
	client, err := NewCloudShellClient(ctx, proxyURL)
	if err != nil {
		return err
	}

	env, err := client.GetEnvironment(ctx)
	if err != nil {
		return err
	}

	fmt.Printf("State:      %s\n", env.State)
	if env.State == "RUNNING" {
		fmt.Printf("Username:   %s\n", env.SSHUsername)
		fmt.Printf("Host:       %s\n", env.SSHHost)
		fmt.Printf("Port:       %d\n", env.SSHPort)
		fmt.Printf("PublicKeys: %d configured\n", len(env.PublicKeys))
	}
	return nil
}

func runStart(ctx context.Context, proxyURL *url.URL) error {
	client, err := NewCloudShellClient(ctx, proxyURL)
	if err != nil {
		return err
	}

	env, err := client.EnsureRunning(ctx)
	if err != nil {
		return err
	}
	fmt.Printf("Cloud Shell is ready: %s@%s:%d\n", env.SSHUsername, env.SSHHost, env.SSHPort)
	return nil
}

func runAddKey(ctx context.Context, proxyURL *url.URL, keyOrPath string) error {
	keyContent := keyOrPath
	if data, err := os.ReadFile(keyOrPath); err == nil {
		keyContent = string(data)
	} else if !strings.HasPrefix(strings.TrimSpace(keyOrPath), "ssh-") &&
		!strings.HasPrefix(strings.TrimSpace(keyOrPath), "ecdsa-") {
		return fmt.Errorf("cannot read public key file %q: %w", keyOrPath, err)
	}

	fields := strings.Fields(keyContent)
	if len(fields) < 2 {
		return fmt.Errorf("invalid SSH public key format (expected: <type> <base64-key>)")
	}
	if fields[0] == "ssh-ed25519" {
		return fmt.Errorf("Google Cloud Shell API does not support ssh-ed25519; please use rsa or ecdsa")
	}
	normalizedKey := fields[0] + " " + fields[1]

	client, err := NewCloudShellClient(ctx, proxyURL)
	if err != nil {
		return err
	}

	if err := client.AddPublicKey(ctx, normalizedKey); err != nil {
		return err
	}
	fmt.Println("Public key added successfully.")
	return nil
}

func printUsage() {
	fmt.Fprintln(os.Stderr, `Usage:
  gcs [--proxy <url>] tunnel                               Wake Cloud Shell and open raw TCP tunnel (for SSH ProxyCommand)
  gcs [--proxy <url>] ssh [ssh-flags...] [-- remote-cmd]   Wake Cloud Shell and launch SSH directly
  gcs [--proxy <url>] status                               Show current Cloud Shell status
  gcs [--proxy <url>] start                                Wake Cloud Shell and wait until RUNNING
  gcs [--proxy <url>] add-key <key|file.pub>               Upload an SSH public key to Cloud Shell
  gcs version                                              Print version information

Proxy Formats:
  socks5://127.0.0.1:7890
  socks5://user:pass@127.0.0.1:7890
  http://127.0.0.1:7890
  https://127.0.0.1:8443
  none / direct                                            Bypass environment proxy variables

Environment Variables:
  GCS_PROXY                                                Proxy URL (overrides ALL_PROXY / HTTPS_PROXY / HTTP_PROXY)
  GCS_CREDENTIALS_FILE                                     Override path to OAuth credentials JSON (default: ~/.ssh/gcs_credentials.json)
  GCS_TOKEN_FILE                                           Override path to cached OAuth token JSON (default: ~/.ssh/gcs_token.json)`)
}
