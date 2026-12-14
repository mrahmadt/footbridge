package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// stdioSession drives runStdio over pipes like an MCP client would.
type stdioSession struct {
	t      *testing.T
	in     *io.PipeWriter
	lines  chan map[string]any
	done   chan error
	cancel context.CancelFunc
}

func startStdio(t *testing.T, args ...string) *stdioSession {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	s := &stdioSession{t: t, in: inW, lines: make(chan map[string]any, 16), done: make(chan error, 1), cancel: cancel}
	go func() {
		s.done <- run(ctx, append([]string{"stdio"}, args...), inR, outW, io.Discard)
		outW.Close()
	}()
	go func() {
		scanner := bufio.NewScanner(outR)
		for scanner.Scan() {
			var msg map[string]any
			if err := json.Unmarshal(scanner.Bytes(), &msg); err != nil {
				t.Errorf("stdout carried a non-JSON line: %q", scanner.Text())
				continue
			}
			s.lines <- msg
		}
		close(s.lines)
	}()
	t.Cleanup(func() {
		cancel()
		inW.Close()
		<-s.done
	})
	return s
}

func (s *stdioSession) send(msg string) {
	s.t.Helper()
	if _, err := io.WriteString(s.in, msg+"\n"); err != nil {
		s.t.Fatal(err)
	}
}

func (s *stdioSession) next() map[string]any {
	s.t.Helper()
	select {
	case msg, ok := <-s.lines:
		if !ok {
			s.t.Fatal("stdout closed")
		}
		return msg
	case <-time.After(10 * time.Second):
		s.t.Fatal("timed out waiting for a stdio message")
	}
	return nil
}

func (s *stdioSession) quiet(d time.Duration) {
	s.t.Helper()
	select {
	case msg := <-s.lines:
		s.t.Fatalf("unexpected stdio message: %v", msg)
	case <-time.After(d):
	}
}

func errorCode(msg map[string]any) int {
	e, _ := msg["error"].(map[string]any)
	code, _ := e["code"].(float64)
	return int(code)
}

func TestStdioRelaysWithTheClientsKeyAndNegotiatedVersion(t *testing.T) {
	var mu sync.Mutex
	versions := map[string]string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer key-one" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var msg rpcMessage
		_ = json.NewDecoder(r.Body).Decode(&msg)
		mu.Lock()
		versions[msg.Method] = r.Header.Get("MCP-Protocol-Version")
		mu.Unlock()
		switch msg.Method {
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "initialize":
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, "{\n \"jsonrpc\": \"2.0\", \"id\": "+string(msg.ID)+", \"result\": {\"protocolVersion\": \"2025-06-18\"}\n}")
		default:
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":"+string(msg.ID)+",\"result\":{\"tools\":[]}}\n\n")
		}
	}))
	defer server.Close()
	t.Setenv("FOOTBRIDGE_API_KEY", "key-one")
	s := startStdio(t, "--endpoint", server.URL+"/mcp")

	s.send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`)
	if got := s.next(); got["id"] != float64(1) || got["result"] == nil {
		t.Fatalf("initialize = %v", got)
	}
	s.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	s.send(`{"jsonrpc":"2.0","id":"two","method":"tools/list"}`)
	if got := s.next(); got["id"] != "two" || got["result"] == nil {
		t.Fatalf("tools/list = %v", got)
	}
	s.quiet(100 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if versions["initialize"] != "" || versions["tools/list"] != "2025-06-18" {
		t.Fatalf("protocol headers = %v", versions)
	}
}

func TestStdioReportsRejectedKeysAndAnUnavailableEngine(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	defer server.Close()
	t.Setenv("FOOTBRIDGE_API_KEY", "revoked")
	s := startStdio(t, "--endpoint", server.URL+"/mcp")
	s.send(`{"jsonrpc":"2.0","id":7,"method":"tools/list"}`)
	if got := s.next(); got["id"] != float64(7) || errorCode(got) != codeUnauthorized {
		t.Fatalf("revoked key = %v", got)
	}

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := "http://" + listener.Addr().String() + "/mcp"
	listener.Close()
	down := startStdio(t, "--endpoint", closed)
	down.send(`{"jsonrpc":"2.0","id":8,"method":"tools/list"}`)
	if got := down.next(); got["id"] != float64(8) || errorCode(got) != codeEngineUnavailable {
		t.Fatalf("engine down = %v", got)
	}
	down.send(`not json`)
	if got := down.next(); errorCode(got) != -32700 {
		t.Fatalf("malformed line = %v", got)
	}
}

func TestStdioRefusesEndpointsOffThisMacAndMissingKeys(t *testing.T) {
	t.Setenv("FOOTBRIDGE_API_KEY", "")
	if err := run(context.Background(), []string{"stdio", "--endpoint", "http://127.0.0.1:1/mcp"}, strings.NewReader(""), io.Discard, io.Discard); err == nil {
		t.Fatal("missing key accepted")
	}
	t.Setenv("FOOTBRIDGE_API_KEY", "k")
	for _, endpoint := range []string{"http://192.0.2.10:39281/mcp", "https://127.0.0.1:39281/mcp", "http://user@127.0.0.1/mcp", "http://example.com/mcp"} {
		if err := run(context.Background(), []string{"stdio", "--endpoint", endpoint}, strings.NewReader(""), io.Discard, io.Discard); err == nil {
			t.Fatalf("endpoint %s accepted", endpoint)
		}
	}
}

func TestStdioCancellationAbortsTheInFlightRequest(t *testing.T) {
	aborted := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
		close(aborted)
	}))
	defer server.Close()
	t.Setenv("FOOTBRIDGE_API_KEY", "k")
	s := startStdio(t, "--endpoint", server.URL+"/mcp")
	s.send(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"slow"}}`)
	time.Sleep(50 * time.Millisecond)
	s.send(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":3}}`)
	select {
	case <-aborted:
	case <-time.After(5 * time.Second):
		t.Fatal("cancellation did not reach the HTTP request")
	}
	s.quiet(100 * time.Millisecond)
}

// TestServeAndStdioEnforceClientIdentityEndToEnd runs the real engine with a
// stand-in native bridge, creates a client over the control channel, and
// connects through the stdio proxy discovered from runtime.json.
func TestServeAndStdioEnforceClientIdentityEndToEnd(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "support")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	config := `{"version":1,"local_port":` + strconv.Itoa(port) + `}`
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	bridge := filepath.Join(t.TempDir(), "bridge")
	if err := os.WriteFile(bridge, []byte("#!/bin/sh\necho '{\"ok\":true,\"result\":{}}'\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	controlR, controlW := io.Pipe()
	eventsR, eventsW := io.Pipe()
	served := make(chan error, 1)
	go func() {
		err := run(context.Background(), []string{"serve", "--support-dir", dir, "--bridge", bridge}, controlR, eventsW, io.Discard)
		if err != nil {
			t.Errorf("serve: %v", err)
		}
		served <- err
		controlR.Close()
		eventsW.Close()
	}()
	replies := bufio.NewScanner(eventsR)
	sequence := 0
	control := func(op string, params any) map[string]any {
		t.Helper()
		sequence++
		id := strconv.Itoa(sequence)
		line, _ := json.Marshal(map[string]any{"id": id, "op": op, "params": params})
		if _, err := controlW.Write(append(line, '\n')); err != nil {
			t.Fatal(err)
		}
		for replies.Scan() {
			var reply map[string]any
			if err := json.Unmarshal(replies.Bytes(), &reply); err != nil {
				t.Fatalf("control output %q", replies.Text())
			}
			if reply["id"] != id {
				continue
			}
			if reply["ok"] != true {
				t.Fatalf("%s failed: %v", op, reply)
			}
			result, _ := reply["result"].(map[string]any)
			return result
		}
		t.Fatalf("control channel closed during %s", op)
		return nil
	}
	if hello := control("hello", nil); hello["version"] != version {
		t.Fatalf("hello = %v", hello)
	}
	control("integrations.set", map[string]any{"integration": "contacts", "enabled": true})
	created := control("clients.create", map[string]any{"name": "Stdio test", "grants": []string{"contacts"}})
	key, _ := created["api_key"].(string)
	client, _ := created["client"].(map[string]any)
	if key == "" || client["id"] == nil {
		t.Fatalf("clients.create = %v", created)
	}

	t.Setenv("FOOTBRIDGE_API_KEY", key)
	s := startStdio(t, "--support-dir", dir)
	s.send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`)
	if got := s.next(); got["result"] == nil {
		t.Fatalf("initialize = %v", got)
	}
	s.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	s.send(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	listed := s.next()
	result, _ := listed["result"].(map[string]any)
	tools, _ := result["tools"].([]any)
	var names []string
	for _, tool := range tools {
		names = append(names, tool.(map[string]any)["name"].(string))
	}
	if strings.Join(names, ",") != "contacts_get_all,contacts_search" {
		t.Fatalf("stdio client sees %v", names)
	}
	s.send(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"mail_search_messages","arguments":{"query":"x"}}}`)
	denied := s.next()
	callResult, _ := denied["result"].(map[string]any)
	if callResult["isError"] != true || !strings.Contains(string(mustJSON(t, callResult)), "integration_disabled") {
		t.Fatalf("ungranted call over stdio = %v", denied)
	}

	control("clients.access", map[string]any{"id": client["id"], "integration": "contacts", "access": "full"})
	s.send(`{"jsonrpc":"2.0","id":4,"method":"tools/list"}`)
	listed = s.next()
	result, _ = listed["result"].(map[string]any)
	tools, _ = result["tools"].([]any)
	names = nil
	for _, tool := range tools {
		names = append(names, tool.(map[string]any)["name"].(string))
	}
	if strings.Join(names, ",") != "contacts_create,contacts_get_all,contacts_search,contacts_update" {
		t.Fatalf("full-access stdio client sees %v", names)
	}
	control("clients.access", map[string]any{"id": client["id"], "integration": "contacts", "access": "read_only"})
	s.send(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"contacts_create","arguments":{}}}`)
	denied = s.next()
	callResult, _ = denied["result"].(map[string]any)
	if callResult["isError"] != true || !strings.Contains(string(mustJSON(t, callResult)), "read_only") {
		t.Fatalf("write after downgrade over stdio = %v", denied)
	}

	control("clients.revoke", map[string]any{"id": client["id"]})
	s.send(`{"jsonrpc":"2.0","id":6,"method":"tools/list"}`)
	if got := s.next(); errorCode(got) != codeUnauthorized {
		t.Fatalf("revoked client over stdio = %v", got)
	}

	controlW.Close()
	select {
	case err := <-served:
		if err != nil {
			t.Fatalf("serve returned %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("serve did not stop when its control channel closed")
	}
	if _, err := os.Stat(filepath.Join(dir, "runtime.json")); !os.IsNotExist(err) {
		t.Fatal("runtime.json left behind after shutdown")
	}
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
