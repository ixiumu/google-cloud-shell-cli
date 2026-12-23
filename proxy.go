package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	xproxy "golang.org/x/net/proxy"
)

const (
	tcpDialTimeout = 15 * time.Second
	tcpKeepAlive   = 30 * time.Second
)

// resolveProxyURL resolves the proxy address based on the following order of priority:
// --proxy > GCS_PROXY > ALL_PROXY > HTTPS_PROXY > HTTP_PROXY.
// Passing "none" or "direct" will explicitly disable the proxy.
func resolveProxyURL(explicit string) (*url.URL, error) {
	raw := strings.TrimSpace(explicit)
	if raw == "" {
		for _, key := range []string{
			envProxy,
			"ALL_PROXY", "all_proxy",
			"HTTPS_PROXY", "https_proxy",
			"HTTP_PROXY", "http_proxy",
		} {
			if val := strings.TrimSpace(os.Getenv(key)); val != "" {
				raw = val
				break
			}
		}
	}

	if raw == "" || strings.EqualFold(raw, "none") || strings.EqualFold(raw, "direct") {
		return nil, nil
	}

	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid proxy URL %q: %w", raw, err)
	}

	switch strings.ToLower(u.Scheme) {
	case "http", "https", "socks5", "socks5h":
	default:
		return nil, fmt.Errorf("unsupported proxy scheme %q (supported: socks5, socks5h, http, https)", u.Scheme)
	}

	if u.Host == "" {
		return nil, fmt.Errorf("proxy URL %q is missing host:port", raw)
	}

	if strings.HasPrefix(strings.ToLower(u.Scheme), "socks5") && u.Port() == "" {
		return nil, fmt.Errorf("SOCKS5 proxy URL %q must include a port (e.g. socks5://127.0.0.1:1080)", raw)
	}
	return u, nil
}

// newHTTPClient creates an HTTP client that supports custom proxies and timeouts.
func newHTTPClient(proxyURL *url.URL, timeout time.Duration) *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if proxyURL != nil {
		u := *proxyURL
		if strings.EqualFold(u.Scheme, "socks5h") {
			u.Scheme = "socks5"
		}
		tr.Proxy = http.ProxyURL(&u)
	} else {
		tr.Proxy = nil
	}
	return &http.Client{
		Transport: tr,
		Timeout:   timeout,
	}
}

// dialTarget establishes a TCP connection to the target address; if a proxy is configured, it automatically tunnels the connection via SOCKS5 or HTTP/HTTPS CONNECT.
func dialTarget(ctx context.Context, targetAddr string, proxyURL *url.URL) (net.Conn, error) {
	baseDialer := &net.Dialer{
		Timeout:   tcpDialTimeout,
		KeepAlive: tcpKeepAlive,
	}

	if proxyURL == nil {
		return baseDialer.DialContext(ctx, "tcp", targetAddr)
	}

	switch strings.ToLower(proxyURL.Scheme) {
	case "socks5", "socks5h":
		return dialSOCKS5(ctx, baseDialer, proxyURL, targetAddr)
	case "http", "https":
		return dialHTTPConnect(ctx, baseDialer, proxyURL, targetAddr)
	default:
		return nil, fmt.Errorf("unsupported proxy scheme: %s", proxyURL.Scheme)
	}
}

func dialSOCKS5(ctx context.Context, baseDialer *net.Dialer, proxyURL *url.URL, targetAddr string) (net.Conn, error) {
	var auth *xproxy.Auth
	if proxyURL.User != nil {
		pw, _ := proxyURL.User.Password()
		auth = &xproxy.Auth{
			User:     proxyURL.User.Username(),
			Password: pw,
		}
	}

	d, err := xproxy.SOCKS5("tcp", proxyURL.Host, auth, baseDialer)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize SOCKS5 dialer: %w", err)
	}
	if cd, ok := d.(xproxy.ContextDialer); ok {
		return cd.DialContext(ctx, "tcp", targetAddr)
	}
	return d.Dial("tcp", targetAddr)
}

func dialHTTPConnect(ctx context.Context, baseDialer *net.Dialer, proxyURL *url.URL, targetAddr string) (net.Conn, error) {
	proxyAddr := proxyURL.Host
	if _, _, err := net.SplitHostPort(proxyAddr); err != nil {
		if strings.EqualFold(proxyURL.Scheme, "https") {
			proxyAddr = net.JoinHostPort(proxyAddr, "443")
		} else {
			proxyAddr = net.JoinHostPort(proxyAddr, "80")
		}
	}

	conn, err := baseDialer.DialContext(ctx, "tcp", proxyAddr)
	if err != nil {
		return nil, fmt.Errorf("failed to connect to proxy %s: %w", proxyAddr, err)
	}

	if strings.EqualFold(proxyURL.Scheme, "https") {
		tlsConn := tls.Client(conn, &tls.Config{
			ServerName: proxyURL.Hostname(),
			MinVersion: tls.VersionTLS12,
		})
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("TLS handshake with HTTPS proxy failed: %w", err)
		}
		conn = tlsConn
	}

	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	} else {
		_ = conn.SetDeadline(time.Now().Add(tcpDialTimeout))
	}

	req := &http.Request{
		Method: http.MethodConnect,
		URL:    &url.URL{Opaque: targetAddr},
		Host:   targetAddr,
		Header: make(http.Header),
	}
	req.Header.Set("User-Agent", "gcs-cli/"+version)
	if proxyURL.User != nil {
		pw, _ := proxyURL.User.Password()
		cred := base64.StdEncoding.EncodeToString([]byte(proxyURL.User.Username() + ":" + pw))
		req.Header.Set("Proxy-Authorization", "Basic "+cred)
	}

	if err := req.Write(conn); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("failed to send CONNECT request to proxy: %w", err)
	}

	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("failed to read CONNECT response from proxy: %w", err)
	}
	_ = resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		_ = conn.Close()
		return nil, fmt.Errorf("proxy CONNECT rejected with status %s", resp.Status)
	}

	// Remove the timeout constraint for the handshake phase to restore long-lived connection behavior
	_ = conn.SetDeadline(time.Time{})

	// Prevent bufio.Reader from pre-reading the remote SSH banner, which would cause the handshake to hang.
	if br.Buffered() > 0 {
		return &bufferedConn{Conn: conn, r: br}, nil
	}
	return conn, nil
}

type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (b *bufferedConn) Read(p []byte) (int, error) {
	return b.r.Read(p)
}

func (b *bufferedConn) CloseWrite() error {
	if cw, ok := b.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return nil
}
