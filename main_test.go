package main

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func startProxy(t *testing.T) *httptest.Server {
	t.Helper()
	p := newProxy()
	server := httptest.NewServer(p)
	t.Cleanup(server.Close)
	t.Cleanup(p.transport.CloseIdleConnections)
	return server
}

func TestForwardHTTP(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read request: %v", err)
		}
		if r.Method != http.MethodPost || r.URL.RequestURI() != "/hello?q=test" || string(body) != "payload" {
			t.Errorf("unexpected request: %s %s body=%q", r.Method, r.URL, body)
		}
		for _, name := range []string{"Connection", "X-Hop", "Proxy-Authorization", "Proxy-Connection"} {
			if value := r.Header.Get(name); value != "" {
				t.Errorf("forwarded hop header %s: %q", name, value)
			}
		}
		if r.Header.Get("X-End-To-End") != "keep" {
			t.Error("end-to-end header was not preserved")
		}
		w.Header().Set("Connection", "X-Response-Hop")
		w.Header().Set("X-Response-Hop", "remove")
		w.Header().Set("X-Response", "keep")
		w.WriteHeader(http.StatusCreated)
		fmt.Fprint(w, "upstream response")
	}))
	defer upstream.Close()
	proxyURL, err := url.Parse(startProxy(t).URL)
	if err != nil {
		t.Fatal(err)
	}
	transport := &http.Transport{Proxy: http.ProxyURL(proxyURL)}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	request, err := http.NewRequest(http.MethodPost, upstream.URL+"/hello?q=test", strings.NewReader("payload"))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Connection", "X-Hop")
	request.Header.Set("X-Hop", "remove")
	request.Header.Set("Proxy-Authorization", "Basic dGVzdDp0ZXN0")
	request.Header.Set("Proxy-Connection", "keep-alive")
	request.Header.Set("X-End-To-End", "keep")
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusCreated || string(body) != "upstream response" {
		t.Fatalf("unexpected response: %s body=%q", response.Status, body)
	}
	if response.Header.Get("X-Response-Hop") != "" || response.Header.Get("X-Response") != "keep" {
		t.Fatalf("unexpected response headers: %v", response.Header)
	}
}

func TestHTTPSConnect(t *testing.T) {
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "secure response")
	}))
	defer upstream.Close()
	proxyURL, err := url.Parse(startProxy(t).URL)
	if err != nil {
		t.Fatal(err)
	}
	// Trust only the test server's certificate, using its configured client.
	client := upstream.Client()
	transport := client.Transport.(*http.Transport).Clone()
	transport.Proxy = http.ProxyURL(proxyURL)
	defer transport.CloseIdleConnections()
	client = &http.Client{Transport: transport, Timeout: 5 * time.Second}
	response, err := client.Get(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != "secure response" {
		t.Fatalf("unexpected tunneled response: %q", body)
	}
}

func TestConnectPreservesBufferedDataAndHalfClose(t *testing.T) {
	upstream, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer upstream.Close()
	result := make(chan error, 1)
	go func() {
		conn, err := upstream.Accept()
		if err != nil {
			result <- err
			return
		}
		defer conn.Close()
		if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
			result <- err
			return
		}
		body, err := io.ReadAll(conn)
		if err == nil && string(body) != "buffered payload" {
			err = fmt.Errorf("unexpected tunnel payload: %q", body)
		}
		if err == nil {
			_, err = io.WriteString(conn, "reply after EOF")
		}
		result <- err
	}()
	var traces bytes.Buffer
	p := newProxy()
	p.trace = log.New(&traces, "", 0)
	done := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		p.ServeHTTP(w, r)
	}))
	defer server.Close()
	defer p.transport.CloseIdleConnections()
	client, err := net.DialTimeout("tcp", server.Listener.Addr().String(), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if err := client.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	target := upstream.Addr().String()
	if _, err := fmt.Fprintf(client, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\nbuffered payload", target, target); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(client)
	response, err := http.ReadResponse(reader, &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT status: %s", response.Status)
	}
	if err := client.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	reply, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if string(reply) != "reply after EOF" {
		t.Fatalf("unexpected tunnel reply: %q", reply)
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("proxy did not finish tracing the tunnel")
	}
	for _, want := range []string{
		`method="CONNECT"`, `target="` + target + `"`, "started",
		"tunnel established status=200", "completed status=200",
		"uploaded_bytes=16", "downloaded_bytes=15", "duration=",
	} {
		if !strings.Contains(traces.String(), want) {
			t.Errorf("missing %q in tunnel trace:\n%s", want, traces.String())
		}
	}
}

func TestTraceHTTP(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprint(w, "traced response")
	}))
	defer upstream.Close()
	p := newProxy()
	defer p.transport.CloseIdleConnections()
	var traces bytes.Buffer
	p.trace = log.New(&traces, "", 0)
	request := httptest.NewRequest(http.MethodGet, upstream.URL+"/trace?token=query-secret", nil)
	request.URL.User = url.UserPassword("private-user", "private-password")
	request.Header.Set("Authorization", "Bearer header-secret")
	recorder := httptest.NewRecorder()
	p.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusCreated || recorder.Body.String() != "traced response" {
		t.Fatalf("unexpected traced response: status=%d body=%q", recorder.Code, recorder.Body.String())
	}
	for _, want := range []string{
		"TRACE", `client="` + request.RemoteAddr + `"`, `method="GET"`,
		`target="` + request.Host + `/trace"`, "started",
		"completed status=201 response_bytes=15 duration=",
	} {
		if !strings.Contains(traces.String(), want) {
			t.Errorf("missing %q in HTTP trace:\n%s", want, traces.String())
		}
	}
	for _, secret := range []string{"private-user", "private-password", "header-secret", "query-secret", "traced response"} {
		if strings.Contains(traces.String(), secret) {
			t.Errorf("trace exposed %q", secret)
		}
	}
}

func TestRejectInvalidTargets(t *testing.T) {
	p := newProxy()
	defer p.transport.CloseIdleConnections()
	for _, test := range []struct {
		method string
		target string
	}{
		{http.MethodGet, "/relative"},
		{http.MethodGet, "ftp://example.com/file"},
		{http.MethodConnect, "example.com"},
		{http.MethodConnect, "example.com:0"},
		{http.MethodConnect, "example.com:65536"},
		{http.MethodConnect, "example.com:https"},
	} {
		t.Run(test.method+" "+test.target, func(t *testing.T) {
			var traces bytes.Buffer
			p.trace = log.New(&traces, "", 0)
			target := test.target
			if test.method == http.MethodConnect {
				target = "example.com:443"
			}
			request := httptest.NewRequest(test.method, target, nil)
			if test.method == http.MethodConnect {
				request.Host = test.target
			}
			recorder := httptest.NewRecorder()
			p.ServeHTTP(recorder, request)
			if recorder.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400", recorder.Code)
			}
			if !strings.Contains(traces.String(), "completed status=400") {
				t.Fatalf("missing rejection trace:\n%s", traces.String())
			}
		})
	}
}
