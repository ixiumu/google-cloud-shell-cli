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
	"strings"
)

// runTunnel operates as a ProxyCommand for OpenSSH:
// 1. It outputs the wake-up progress via stderr;
// 2. Once awakened, it establishes the underlying TCP connection (either direct or via a SOCKS5/HTTP/HTTPS proxy);
// 3. It transparently passes stdin/stdout to the outer SSH client, effectively avoiding nested SSH sessions.
func runTunnel(ctx context.Context, proxyURL *url.URL) error {
	client, err := NewCloudShellClient(ctx, proxyURL)
	if err != nil {
		return err
	}

	env, err := client.EnsureRunning(ctx)
	if err != nil {
		return err
	}

	addr := net.JoinHostPort(env.SSHHost, fmt.Sprintf("%d", env.SSHPort))
	if proxyURL != nil {
		log.Printf("[gcs] establishing TCP tunnel to %s via %s...", addr, proxyURL.Redacted())
	} else {
		log.Printf("[gcs] establishing direct TCP tunnel to %s...", addr)
	}

	conn, err := dialTarget(ctx, addr, proxyURL)
	if err != nil {
		return fmt.Errorf("failed to dial %s: %w", addr, err)
	}
	defer conn.Close()

	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-done:
		}
	}()

	go func() {
		_, _ = io.Copy(conn, os.Stdin)
		if cw, ok := conn.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
	}()

	_, copyErr := io.Copy(os.Stdout, conn)
	if ctx.Err() != nil || isBenignCloseErr(copyErr) {
		return nil
	}
	return copyErr
}

func isBenignCloseErr(err error) bool {
	if err == nil || errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "pipe is being closed") ||
		strings.Contains(msg, "pipe has been ended") ||
		strings.Contains(msg, "broken pipe") ||
		strings.Contains(msg, "connection reset") ||
		strings.Contains(msg, "forcibly closed")
}
