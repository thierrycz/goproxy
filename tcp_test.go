package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"strings"
	"syscall"
	"testing"
	"time"
)

type traceWriter chan string

func (w traceWriter) Write(data []byte) (int, error) {
	w <- string(data)
	return len(data), nil
}

func readTCPTrace(t *testing.T, logs traceWriter) string {
	t.Helper()
	var trace strings.Builder
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		select {
		case line := <-logs:
			trace.WriteString(line)
			if strings.Contains(line, "completed") {
				return trace.String()
			}
		case <-timer.C:
			t.Fatal("TCP trace did not complete")
			return ""
		}
	}
}

func startTCPRedirect(t *testing.T, p *proxy, target string) net.Listener {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- p.serveTCP(listener, target) }()
	t.Cleanup(func() {
		listener.Close()
		select {
		case err := <-done:
			if !errors.Is(err, net.ErrClosed) {
				t.Errorf("unexpected TCP listener error: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("TCP listener did not stop")
		}
	})
	return listener
}

func TestTCPRedirect(t *testing.T) {
	for _, upstreamFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("upstream_half_closes_first=%t", upstreamFirst), func(t *testing.T) {
			upstream, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer upstream.Close()
			payload := []byte("\x00\xffraw client payload\r\n")
			reply := []byte("\x01\xferaw server payload\r\n")
			serveUpstream := func() error {
				conn, err := upstream.Accept()
				if err != nil {
					return err
				}
				defer conn.Close()
				if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
					return err
				}
				sendReply := func() error {
					if _, err := conn.Write(reply); err != nil {
						return err
					}
					return conn.(*net.TCPConn).CloseWrite()
				}
				if upstreamFirst {
					if err := sendReply(); err != nil {
						return err
					}
				}
				body, err := io.ReadAll(conn)
				if err != nil {
					return err
				}
				if !bytes.Equal(body, payload) {
					return fmt.Errorf("TCP payload changed: got %q, want %q", body, payload)
				}
				if !upstreamFirst {
					return sendReply()
				}
				return nil
			}
			upstreamDone := make(chan error, 1)
			go func() { upstreamDone <- serveUpstream() }()

			p := newProxy()
			defer p.transport.CloseIdleConnections()
			logs := make(traceWriter, 16)
			p.trace = log.New(logs, "", 0)
			listener := startTCPRedirect(t, p, upstream.Addr().String())
			client, err := net.DialTimeout("tcp", listener.Addr().String(), 5*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			if err := client.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Fatal(err)
			}
			readReply := func() {
				t.Helper()
				body, err := io.ReadAll(client)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(body, reply) {
					t.Fatalf("TCP reply changed: got %q, want %q", body, reply)
				}
			}
			if upstreamFirst {
				readReply()
			}
			if _, err := client.Write(payload); err != nil {
				t.Fatal(err)
			}
			if err := client.(*net.TCPConn).CloseWrite(); err != nil {
				t.Fatal(err)
			}
			if !upstreamFirst {
				readReply()
			}
			if err := <-upstreamDone; err != nil {
				t.Fatal(err)
			}
			trace := readTCPTrace(t, logs)
			for _, want := range []string{
				"TRACE mode=TCP", `client="`, `target="` + upstream.Addr().String() + `"`,
				"started", "tunnel established", "completed",
				fmt.Sprintf("uploaded_bytes=%d", len(payload)),
				fmt.Sprintf("downloaded_bytes=%d", len(reply)), "duration=",
			} {
				if !strings.Contains(trace, want) {
					t.Errorf("missing %q in TCP trace:\n%s", want, trace)
				}
			}
			if strings.Contains(trace, "raw client payload") || strings.Contains(trace, "raw server payload") {
				t.Errorf("TCP trace exposed payloads:\n%s", trace)
			}
		})
	}
}

func TestTCPRedirectDialFailure(t *testing.T) {
	p := newProxy()
	defer p.transport.CloseIdleConnections()
	p.dialer.Control = func(string, string, syscall.RawConn) error {
		return errors.New("test dial failure")
	}
	logs := make(traceWriter, 16)
	p.trace = log.New(logs, "", 0)
	listener := startTCPRedirect(t, p, "127.0.0.1:9000")
	client, err := net.DialTimeout("tcp", listener.Addr().String(), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if err := client.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(client)
	if err != nil {
		t.Fatalf("read closed TCP connection: %v", err)
	}
	if len(body) != 0 {
		t.Fatalf("unexpected data on dial failure: %q", body)
	}
	trace := readTCPTrace(t, logs)
	if strings.Contains(trace, "tunnel established") ||
		!strings.Contains(trace, "completed uploaded_bytes=0 downloaded_bytes=0") {
		t.Fatalf("unexpected failed connection trace:\n%s", trace)
	}
}
