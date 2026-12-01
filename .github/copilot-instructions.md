# Repository instructions

## Commands

- Go version: 1.22 or newer.
- Run the complete test suite: `go test ./...`
- Run one test: `go test -run 'TestForwardHTTP' .`
- Run tests verbatim with the package: `go test .`
- Run static analysis: `go vet ./...`
- Format Go files: `gofmt -w main.go main_test.go tcp_test.go`
- Run from source: `go run . -host 127.0.0.1 -port 8080`
- Build locally: `go build -o proxygo.exe .` (omit or change `-o` as appropriate for the host OS)
- Cross-compile for 64-bit Windows: `GOOS=windows GOARCH=amd64 go build -o proxygo.exe .`
- Start trace mode: `go run . -trace -port 8888`

There is no Makefile, package-manager manifest, or configured linter. `gobuild.sh` is a Windows cross-build helper for the maintainer's local `/mnt/c/temp/perso/download` path; do not assume that destination is available on other machines.

## Architecture

This is a dependency-free, single-package Go application in `main.go`; `package main` contains the executable entry point and the proxy implementation. HTTP and TCP proxy behavior share the `proxy` and `relayTCP` abstractions:

- `newProxy()` clones `http.DefaultTransport`, disables HTTP proxy discovery and compression, and creates a dialer with connection timeouts.
- `ServeHTTP` handles regular absolute HTTP/HTTPS requests and `CONNECT`.
- Regular requests are round-tripped through the cloned transport after hop-by-hop headers are removed. The original request URI is cleared and end-to-end headers are preserved.
- `CONNECT` validates `host:port`, dials the target, hijacks the client connection, sends `200 Connection Established`, and relays bytes bidirectionally.
- `-target-port` replaces HTTP serving: `serveTCP` accepts connections and `redirectTCP` relays every accepted socket to fixed IPv4 `127.0.0.1:<target-port>`.
- `relayTCP` preserves half-closes with `CloseWrite`/EOF semantics while relaying both directions concurrently.

The server is intentionally listener-oriented: normal mode uses `http.Server.Serve` on a `net.Listener`; TCP mode owns an accept loop and creates a goroutine per accepted connection.

## Key conventions

- Keep `main.go`, `main_test.go`, and `tcp_test.go` as the package's three implementation/test surfaces; tests use the standard library and `httptest`, with no external test dependencies.
- Test focused behavior with `go test -run 'TestName' .`; subtests can be selected with `go test -run 'TestName/SubtestName' .`.
- HTTP forwarding must validate absolute `http`/`https` URLs and reject unsupported schemes or relative targets.
- Always remove hop-by-hop headers from both forwarded HTTP requests and responses. Preserve end-to-end headers.
- Do not add destination filtering or authentication unless the request explicitly changes the project's security model. The proxy is trusted-network-only by design and the README documents that model.
- Tracing is opt-in via `p.trace != nil` and logs to stderr by default. Trace records may include destination hosts and paths, but must never include headers, credentials, query secrets, bodies, or payloads.
- Existing error logging remains active independently of `-trace`; it is used for dial, hijack, and relay failures.
- Validate listener ports as 1-65535 and reject `target-port == port`.
- Raw TCP mode is IPv4 localhost-only for upstream targets. It must carry bytes unchanged and preserve one-way EOF/half-close behavior.
- `run-proxy.cmd` is a Windows launcher that must remain beside `proxygo.exe`. No-argument behavior starts TCP redirection to port 9000; a port argument starts HTTP proxy mode on port 8888.
