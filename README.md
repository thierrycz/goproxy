# proxygo

Small, dependency-free HTTP forward proxy for Windows (also runs on Linux and
macOS). Supports HTTP requests and HTTPS through CONNECT tunnels; it does not
decrypt HTTPS traffic. Optionally forwards raw TCP to a fixed local port instead.

## Build and run on Windows

Install Go 1.22 or newer, then run in PowerShell from this directory:

```powershell
go build -o proxygo.exe .
.\proxygo.exe -port 8888
```

Or run from source:

```powershell
go run . -port 8888
```

The default address is `127.0.0.1:8080`. Configure your browser or application to
use `127.0.0.1` and your chosen port as its HTTP and HTTPS proxy:

```powershell
curl.exe --proxy http://127.0.0.1:8888 http://example.com
curl.exe --proxy http://127.0.0.1:8888 https://example.com
```

Stop with Ctrl+C. This does not change Windows system proxy settings.

To allow other machines to connect, use `-host 0.0.0.0` and configure Windows
Firewall appropriately. **There is no authentication or destination filtering:**
only expose it to trusted clients on a trusted network, never the public Internet.
Connections between clients and the proxy itself are not TLS-encrypted.

## Windows command launcher

Keep [run-proxy.cmd](./run-proxy.cmd) beside the built `proxygo.exe`. With no
argument it starts HTTP proxy mode; with a port number it starts TCP redirection:

```powershell
.\run-proxy.cmd
.\run-proxy.cmd 9000
```

Both use the default listener `127.0.0.1:8080`. The second command forwards to
`127.0.0.1:9000`. The launcher works from any current directory and returns the
executable's exit code. For other listening ports or tracing, run `proxygo.exe`
directly with the flags documented here.

## TCP port redirection

Specify `-target-port` to **replace HTTP proxy mode** with a raw TCP tunnel:

```powershell
.\proxygo.exe -port 8888 -target-port 9000 -trace
```

Every connection to `127.0.0.1:8888` is forwarded to `127.0.0.1:9000`. The
destination is always IPv4 localhost on the machine running proxygo. The target
port must be between 1 and 65535 and must differ from the listening port.
`-host` still controls the listening interface.

Connect clients directly to the listening port; no HTTP proxy configuration or
CONNECT handshake is needed. All TCP bytes are relayed unchanged, including
non-HTTP protocols and TLS. Half-closes are preserved in both directions. This
does not preserve the client's source IP or redirect traffic automatically at the
operating-system level, and does not support UDP.

Without `-target-port`, HTTP proxy behavior is unchanged. With `-trace`, TCP mode
logs connection starts, establishment, duration, and byte counts in each
direction, never payloads. Failed target connections are logged and the client
connection is closed without sending an HTTP response.

Be careful when using `-host 0.0.0.0`: this can expose a localhost-only service to
other machines without adding authentication.

## Trace activity

Enable tracing with `-trace` (off by default):

```powershell
.\proxygo.exe -port 8888 -trace
```

Logs go to stderr and include the client address, request method, destination
host/path, response status, elapsed time, and transferred response bytes.
CONNECT tunnels log when they open and, when they close, the bytes transferred in
each direction. HTTPS URLs inside tunnels and decrypted traffic are not visible.
Headers, bodies, URL credentials, and query strings are not included in trace
messages. Destination hosts and paths can still contain sensitive information;
protect saved logs. Existing error logging remains enabled without `-trace`.

To save stderr (including traces and errors) from PowerShell:

```powershell
.\proxygo.exe -port 8888 -trace 2> proxy.log
```

## Test

```powershell
go test ./...
```

To cross-compile for 64-bit Windows from Linux:

```sh
GOOS=windows GOARCH=amd64 go build -o proxygo.exe .
```
