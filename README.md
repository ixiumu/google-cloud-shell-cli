# Google Cloud Shell CLI (`gcs`)

A lightweight, standalone Go CLI for waking up and connecting to **Google Cloud Shell** over SSH—without installing the full Google Cloud SDK (`gcloud`).

Unlike wrapper scripts that nest SSH connections, `gcs` uses the Google Cloud Shell REST API to wake your environment and opens a **direct raw TCP tunnel** (`gcs tunnel`) for OpenSSH `ProxyCommand`. You get real-time wake-up progress in your terminal followed by a native, single-hop SSH session that works seamlessly in Windows CMD, PowerShell, Git Bash, macOS, Linux, `scp`, and VS Code Remote-SSH.

## Features

- **Zero `gcloud` Dependency**: Compiles to a single, portable binary.
- **Direct TCP Tunnel (No Nested SSH)**: `gcs tunnel` streams raw TCP over `stdin`/`stdout` for OpenSSH `ProxyCommand`, printing wake-up status cleanly to `stderr`.
- **Works Out of the Box**: Falls back to the built-in public OAuth desktop client if no local `gcs_credentials.json` is present, with automatic token refresh and atomic token persistence.
- **Full Proxy Support**: Supports `socks5://`, `socks5h://`, `http://`, and `https://` proxies (with optional authentication) for both Google API calls and SSH TCP tunnels.
- **Direct SSH Mode**: `gcs ssh` wakes Cloud Shell, auto-detects `~/.ssh/gcs_rsa` if present, and launches your system `ssh` client.
- **Cross-Platform**: Handles Windows-specific quirks (`NUL` known-hosts device, pipe close signals, `Ctrl+C` forwarding, browser launch).

## Installation

### Build from Source

Requires **Go 1.26+** and an OpenSSH client (`ssh`, `ssh-keygen`).

```bash
git clone https://github.com/ixiumu/google-cloud-shell-cli.git
cd google-cloud-shell-cli
go mod tidy
```

**Windows:**
```cmd
go build -ldflags="-s -w -X main.version=v2.0.0" -o gcs.exe .
```

**macOS / Linux:**
```bash
go build -ldflags="-s -w -X main.version=v2.0.0" -o gcs .
```

Move the resulting `gcs` / `gcs.exe` binary into a directory in your system `PATH`.

## Quick Start

### 1. Generate an SSH Key Pair

> **Note:** Google Cloud Shell API does **not** support `ssh-ed25519` keys. Use `rsa` or `ecdsa`.

```bash
ssh-keygen -t rsa -b 4096 -f ~/.ssh/gcs_rsa
```

*(On Windows CMD, replace `~/.ssh/gcs_rsa` with `%USERPROFILE%\.ssh\gcs_rsa`.)*

### 2. Upload Your Public Key

On the first run, `gcs` will open your browser to complete Google OAuth authorization and cache the token in `~/.ssh/gcs_token.json`.

**Windows CMD:**
```cmd
gcs.exe add-key %USERPROFILE%\.ssh\gcs_rsa.pub
```

**macOS / Linux / Git Bash:**
```bash
gcs add-key ~/.ssh/gcs_rsa.pub
```

### 3. Find Your Cloud Shell Username

```bash
gcs start
```

Note the username printed in the output (e.g., `Cloud Shell is ready: <username>@34.x.x.x:6000`).

### 4. Configure OpenSSH (`~/.ssh/config`)

Add the following entry to `~/.ssh/config` (on Windows: `%USERPROFILE%\.ssh\config`):

**Windows:**
```sshconfig
Host google-cloud-shell
    User <your-gcp-username>
    IdentityFile ~/.ssh/gcs_rsa
    IdentitiesOnly yes
    StrictHostKeyChecking no
    UserKnownHostsFile NUL
    LogLevel ERROR
    ProxyCommand gcs.exe tunnel
```

**macOS / Linux:**
```sshconfig
Host google-cloud-shell
    User <your-gcp-username>
    IdentityFile ~/.ssh/gcs_rsa
    IdentitiesOnly yes
    StrictHostKeyChecking no
    UserKnownHostsFile /dev/null
    LogLevel ERROR
    ProxyCommand gcs tunnel
```

### 5. Connect

```bash
ssh google-cloud-shell
```

You can also connect directly without editing `~/.ssh/config`:

```bash
gcs ssh
```

## VS Code Remote-SSH

Once `~/.ssh/config` is configured as shown above, simply open the VS Code Remote-SSH palette and connect to **`google-cloud-shell`**. No extra configuration is required.

## Command Reference

```text
Usage:
  gcs [--proxy <url>] tunnel                               Wake Cloud Shell and open raw TCP tunnel (for SSH ProxyCommand)
  gcs [--proxy <url>] ssh [ssh-flags...] [-- remote-cmd]   Wake Cloud Shell and launch SSH directly
  gcs [--proxy <url>] status                               Show current Cloud Shell status
  gcs [--proxy <url>] start                                Wake Cloud Shell and wait until RUNNING
  gcs [--proxy <url>] add-key <key|file.pub>               Upload an SSH public key to Cloud Shell
  gcs version                                              Print version information
```

### Passing SSH Flags and Remote Commands

With `gcs ssh`, arguments before `--` are passed as local SSH flags, and arguments after `--` are executed on the remote host:

```bash
# Port forwarding
gcs ssh -L 8080:localhost:8080

# Custom identity file + remote command
gcs ssh -i ~/.ssh/my_ecdsa -- ls -la
```

*(If `-i` is omitted and `~/.ssh/gcs_rsa` exists, `gcs ssh` automatically uses it with `IdentitiesOnly=yes`.)*

## Proxy Support

`gcs` routes both Google API requests (OAuth + Cloud Shell REST API) and SSH TCP traffic through your configured proxy.

### Supported Formats

- `socks5://127.0.0.1:7890`
- `socks5://user:pass@127.0.0.1:7890`
- `socks5h://127.0.0.1:7890`
- `http://127.0.0.1:7890`
- `https://127.0.0.1:8443`
- `none` or `direct` (explicitly bypasses environment proxy variables)

### Resolution Priority

1. CLI flag: `--proxy <url>`
2. `GCS_PROXY`
3. `ALL_PROXY` / `all_proxy`
4. `HTTPS_PROXY` / `https_proxy`
5. `HTTP_PROXY` / `http_proxy`

### Example in `~/.ssh/config`

```sshconfig
Host google-cloud-shell
    User <your-gcp-username>
    IdentityFile ~/.ssh/gcs_rsa
    IdentitiesOnly yes
    StrictHostKeyChecking no
    UserKnownHostsFile NUL
    LogLevel ERROR
    ProxyCommand gcs.exe tunnel --proxy socks5://127.0.0.1:7890
```

## Authentication & Custom OAuth Credentials

By default, `gcs` checks for `~/.ssh/gcs_credentials.json`. If it does not exist, `gcs` automatically falls back to the built-in public desktop OAuth client.

### Using Your Own GCP OAuth Credentials (Optional)

1. Open the [Google Cloud Console](https://console.cloud.google.com/) and create or select a project.
2. Enable the **Cloud Shell API** (`cloudshell.googleapis.com`).
3. Configure the **OAuth consent screen** (External) and set the publishing status to **In production** (to prevent 7-day refresh token expiration).
4. Create an **OAuth client ID** with application type **Desktop app** and download the JSON file.
5. Save the file to `~/.ssh/gcs_credentials.json` (or point `GCS_CREDENTIALS_FILE` to it).

### Environment Variables

| Variable | Description | Default |
| :--- | :--- | :--- |
| `GCS_PROXY` | Proxy URL (overrides standard proxy env vars) | *(unset)* |
| `GCS_CREDENTIALS_FILE` | Path to custom OAuth client credentials JSON | `~/.ssh/gcs_credentials.json` |
| `GCS_TOKEN_FILE` | Path to cached OAuth token JSON | `~/.ssh/gcs_token.json` |

### Compile-Time Credential Override

You can inject custom default OAuth credentials at build time:

```bash
go build -ldflags="-s -w -X main.version=v2.0.0 -X main.defaultClientID=<id> -X main.defaultClientSecret=<secret>" -o gcs .
```

## License

MIT