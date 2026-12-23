package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
)

// runDirectSSH allows for the direct execution of `gcs ssh [ssh-options...] [-- remote-command...]`.
func runDirectSSH(ctx context.Context, proxyURL *url.URL, extraArgs []string) error {
	// Continue using the external `ctx` during the wake-up phase, allowing the user to cancel by pressing Ctrl+C while waiting for startup.
	client, err := NewCloudShellClient(ctx, proxyURL)
	if err != nil {
		return err
	}

	env, err := client.EnsureRunning(ctx)
	if err != nil {
		return err
	}

	targetHost := env.SSHHost
	targetPort := env.SSHPort

	// When the proxy is enabled, set up a temporary local loopback port to forward SSH traffic to the proxy
	if proxyURL != nil {
		// Use a separate Context to manage the local bridge, avoiding coupling with the external signal Context
		bridgeCtx, cancelBridge := context.WithCancel(context.Background())
		defer cancelBridge()

		remoteAddr := net.JoinHostPort(env.SSHHost, fmt.Sprintf("%d", env.SSHPort))
		bridgePort, closeBridge, err := startLocalProxyBridge(bridgeCtx, remoteAddr, proxyURL)
		if err != nil {
			return fmt.Errorf("failed to start local proxy bridge: %w", err)
		}
		defer closeBridge()

		log.Printf("[gcs] forwarding SSH via %s (local bridge 127.0.0.1:%d)...", proxyURL.Redacted(), bridgePort)
		targetHost = "127.0.0.1"
		targetPort = bridgePort
	}

	nullDevice := "/dev/null"
	if runtime.GOOS == "windows" {
		nullDevice = "NUL"
	}

	sshFlags, remoteCmd := splitSSHArgs(extraArgs)

	args := []string{
		"-p", fmt.Sprintf("%d", targetPort),
		"-o", "StrictHostKeyChecking=no",
		"-o", "UserKnownHostsFile=" + nullDevice,
	}

	// If the user has not manually provided the -i flag, and ~/.ssh/gcs_rsa exists, that private key will be used automatically.
	if !hasIdentityFlag(sshFlags) {
		if sshDir, err := ensureSSHDir(); err == nil {
			defaultKey := filepath.Join(sshDir, "gcs_rsa")
			if _, statErr := os.Stat(defaultKey); statErr == nil {
				args = append(args, "-i", defaultKey, "-o", "IdentitiesOnly=yes")
			}
		}
	}

	args = append(args, sshFlags...)
	args = append(args, fmt.Sprintf("%s@%s", env.SSHUsername, targetHost))
	args = append(args, remoteCmd...)

	log.Printf("[gcs] launching ssh %s@%s -p %d...", env.SSHUsername, env.SSHHost, env.SSHPort)

	// After the wakeup process is complete, ignore Ctrl+C signals from the parent process, leaving terminal interrupt signals to be handled entirely by the ssh child process.
	signal.Ignore(os.Interrupt)

	cmd := exec.Command("ssh", args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			os.Exit(exitErr.ExitCode())
		}
		return err
	}
	return nil
}

func startLocalProxyBridge(ctx context.Context, remoteAddr string, proxyURL *url.URL) (int, func(), error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, nil, err
	}

	go func() {
		for {
			localConn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(lc net.Conn) {
				defer lc.Close()
				remoteConn, dialErr := dialTarget(ctx, remoteAddr, proxyURL)
				if dialErr != nil {
					log.Printf("[gcs] bridge dial error: %v", dialErr)
					return
				}
				defer remoteConn.Close()

				go func() {
					_, _ = io.Copy(remoteConn, lc)
					if cw, ok := remoteConn.(interface{ CloseWrite() error }); ok {
						_ = cw.CloseWrite()
					}
				}()
				_, _ = io.Copy(lc, remoteConn)
			}(localConn)
		}
	}()

	port := ln.Addr().(*net.TCPAddr).Port
	return port, func() { _ = ln.Close() }, nil
}

func splitSSHArgs(args []string) (sshFlags, remoteCmd []string) {
	for i, arg := range args {
		if arg == "--" {
			return args[:i], args[i+1:]
		}
	}
	return args, nil
}

func hasIdentityFlag(flags []string) bool {
	for _, f := range flags {
		if f == "-i" || strings.HasPrefix(f, "-i") {
			return true
		}
	}
	return false
}
