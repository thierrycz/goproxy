package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type proxy struct {
	transport *http.Transport
	dialer    net.Dialer
	trace     *log.Logger
}

func newProxy() *proxy {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DisableCompression = true
	return &proxy{
		transport: transport,
		dialer:    net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second},
	}
}

func main() {
	host := flag.String("host", "127.0.0.1", "IP address or hostname to listen on")
	port := flag.Int("port", 8080, "TCP port to listen on (1-65535)")
	trace := flag.Bool("trace", false, "Log request and tunnel activity to stderr")
	var targetPort int
	flag.Func("target-port", "Forward raw TCP to this port on 127.0.0.1 instead of running an HTTP proxy", func(value string) error {
		port, err := strconv.Atoi(value)
		if err != nil || port < 1 || port > 65535 {
			return errors.New("target-port must be between 1 and 65535")
		}
		targetPort = port
		return nil
	})
	flag.Parse()
	if *port < 1 || *port > 65535 {
		log.Fatal("port must be between 1 and 65535")
	}
	if targetPort == *port {
		log.Fatal("target-port must differ from the listening port")
	}
	address := net.JoinHostPort(*host, strconv.Itoa(*port))
	listener, err := net.Listen("tcp", address)
	if err != nil {
		log.Fatalf("listen: %v", err)
	}
	handler := newProxy()
	if *trace {
		handler.trace = log.Default()
	}
	if targetPort != 0 {
		target := net.JoinHostPort("127.0.0.1", strconv.Itoa(targetPort))
		log.Printf("TCP redirection listening on %s -> %s; press Ctrl+C to stop", listener.Addr(), target)
		log.Fatal(handler.serveTCP(listener, target))
	}
	server := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	log.Printf("Proxy listening on %s; press Ctrl+C to stop", listener.Addr())
	log.Fatal(server.Serve(listener))
}

func (p *proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.tracef(r, "started")
	if r.Method == http.MethodConnect {
		p.connect(w, r)
		return
	}
	started := time.Now()
	status := http.StatusBadRequest
	var responseBytes int64
	defer func() {
		p.tracef(r, "completed status=%d response_bytes=%d duration=%s", status, responseBytes, time.Since(started))
	}()
	if !r.URL.IsAbs() || r.URL.Host == "" ||
		(r.URL.Scheme != "http" && r.URL.Scheme != "https") {
		http.Error(w, "expected an absolute HTTP or HTTPS URL", http.StatusBadRequest)
		return
	}

	out := r.Clone(r.Context())
	out.RequestURI = ""
	removeHopHeaders(out.Header)
	response, err := p.transport.RoundTrip(out)
	if err != nil {
		status = http.StatusBadGateway
		log.Printf("forward request: %v", err)
		http.Error(w, "upstream request failed", http.StatusBadGateway)
		return
	}
	defer response.Body.Close()
	removeHopHeaders(response.Header)
	for name, values := range response.Header {
		for _, value := range values {
			w.Header().Add(name, value)
		}
	}
	status = response.StatusCode
	w.WriteHeader(status)
	responseBytes, err = io.Copy(w, response.Body)
	if err != nil {
		log.Printf("forward response: %v", err)
	}
}

func (p *proxy) connect(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	status := http.StatusBadRequest
	var uploaded, downloaded int64
	defer func() {
		p.tracef(r, "completed status=%d uploaded_bytes=%d downloaded_bytes=%d duration=%s",
			status, uploaded, downloaded, time.Since(started))
	}()
	host, port, err := net.SplitHostPort(r.Host)
	if err != nil || host == "" {
		http.Error(w, "CONNECT requires a host:port target", http.StatusBadRequest)
		return
	}
	portNumber, err := strconv.Atoi(port)
	if err != nil || portNumber < 1 || portNumber > 65535 {
		http.Error(w, "CONNECT requires a port between 1 and 65535", http.StatusBadRequest)
		return
	}
	upstream, err := p.dialer.DialContext(r.Context(), "tcp", r.Host)
	if err != nil {
		status = http.StatusBadGateway
		log.Printf("CONNECT dial: %v", err)
		http.Error(w, "upstream connection failed", http.StatusBadGateway)
		return
	}
	defer upstream.Close()
	status = http.StatusInternalServerError
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		log.Print("CONNECT: response writer does not support hijacking")
		http.Error(w, "tunneling is unavailable", http.StatusInternalServerError)
		return
	}
	client, buffered, err := hijacker.Hijack()
	if err != nil {
		log.Printf("CONNECT hijack: %v", err)
		return
	}
	defer client.Close()
	if err := client.SetDeadline(time.Time{}); err != nil {
		log.Printf("CONNECT clear deadline: %v", err)
		return
	}
	if _, err := io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		log.Printf("CONNECT response: %v", err)
		return
	}
	status = http.StatusOK
	p.tracef(r, "tunnel established status=%d", status)
	// Preserve tunnel bytes already read along with the CONNECT headers.
	uploaded, downloaded = relayTCP(client, upstream, buffered)
}

func (p *proxy) serveTCP(listener net.Listener, target string) error {
	for {
		client, err := listener.Accept()
		if err != nil {
			return fmt.Errorf("accept TCP connection: %w", err)
		}
		go p.redirectTCP(client, target)
	}
}

func (p *proxy) redirectTCP(client net.Conn, target string) {
	defer client.Close()
	started := time.Now()
	tracef := func(format string, args ...any) {
		if p.trace != nil {
			p.trace.Printf("TRACE mode=TCP client=%q target=%q %s",
				client.RemoteAddr().String(), target, fmt.Sprintf(format, args...))
		}
	}
	tracef("started")
	var uploaded, downloaded int64
	defer func() {
		tracef("completed uploaded_bytes=%d downloaded_bytes=%d duration=%s",
			uploaded, downloaded, time.Since(started))
	}()
	upstream, err := p.dialer.Dial("tcp", target)
	if err != nil {
		log.Printf("TCP dial client=%q target=%q: %v", client.RemoteAddr().String(), target, err)
		return
	}
	defer upstream.Close()
	tracef("tunnel established")
	uploaded, downloaded = relayTCP(client, upstream, client)
}

func relayTCP(client, upstream net.Conn, clientReader io.Reader) (uploaded, downloaded int64) {
	closeBoth := func() {
		client.Close()
		upstream.Close()
	}
	transfer := func(dst net.Conn, src io.Reader) int64 {
		n, err := io.Copy(dst, src)
		if err == nil {
			// A clean EOF closes only one direction; the peer may still send data.
			if writer, ok := dst.(interface{ CloseWrite() error }); ok {
				err = writer.CloseWrite()
			} else {
				err = dst.Close()
			}
		}
		if err != nil {
			if !errors.Is(err, net.ErrClosed) {
				log.Printf("TCP relay: %v", err)
			}
			closeBoth()
		}
		return n
	}
	uploadDone := make(chan int64, 1)
	go func() {
		uploadDone <- transfer(upstream, clientReader)
	}()
	downloaded = transfer(client, upstream)
	uploaded = <-uploadDone
	return uploaded, downloaded
}

func (p *proxy) tracef(r *http.Request, format string, args ...any) {
	if p.trace == nil {
		return
	}
	target := r.Host
	if r.Method != http.MethodConnect {
		target += r.URL.EscapedPath()
	}
	p.trace.Printf("TRACE client=%q method=%q target=%q %s",
		r.RemoteAddr, r.Method, target, fmt.Sprintf(format, args...))
}

func removeHopHeaders(header http.Header) {
	for _, connection := range header.Values("Connection") {
		for _, name := range strings.Split(connection, ",") {
			header.Del(strings.TrimSpace(name))
		}
	}
	for _, name := range []string{
		"Connection", "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate",
		"Proxy-Authorization", "TE", "Trailer", "Transfer-Encoding", "Upgrade",
	} {
		header.Del(name)
	}
}

var _ http.Handler = (*proxy)(nil)
