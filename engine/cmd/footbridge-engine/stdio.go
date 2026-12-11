package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const (
	maxStdioMessage  = 8 << 20
	maxProxyResponse = 32 << 20

	// JSON-RPC implementation-defined server errors reported by the proxy
	// itself when the engine cannot answer.
	codeEngineUnavailable = -32001
	codeUnauthorized      = -32002
	codeProxyFailure      = -32003
)

// runStdio relays newline-delimited JSON-RPC between an MCP client on
// stdin/stdout and the running engine's loopback Streamable HTTP endpoint.
// Every request carries the client's own API key, so stdio clients get
// exactly the identity and app grants that key has; the proxy holds no
// privileges of its own.
func runStdio(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("stdio", flag.ContinueOnError)
	flags.SetOutput(stderr)
	endpoint := flags.String("endpoint", "", "loopback MCP endpoint (default: the running app's endpoint)")
	supportDir := flags.String("support-dir", "", "application-support directory used to find the running app")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("stdio accepts no positional arguments")
	}
	key := strings.TrimSpace(os.Getenv("FOOTBRIDGE_API_KEY"))
	if key == "" {
		return errors.New("set FOOTBRIDGE_API_KEY to the API key Footbridge issued for this client")
	}
	if *supportDir == "" {
		dir, err := defaultSupportDir()
		if err != nil {
			return err
		}
		*supportDir = dir
	}
	p := &proxy{
		key:        key,
		supportDir: *supportDir,
		fixed:      *endpoint,
		out:        stdout,
		logger:     log.New(stderr, "footbridge-engine stdio: ", 0),
		inflight:   map[string]context.CancelFunc{},
		client: &http.Client{
			Transport: &http.Transport{Proxy: nil, DisableCompression: true},
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
	if p.fixed != "" {
		if err := validateLoopbackEndpoint(p.fixed); err != nil {
			return err
		}
	}
	return p.serve(ctx, stdin)
}

type proxy struct {
	key        string
	supportDir string
	fixed      string
	client     *http.Client
	logger     *log.Logger

	outMu sync.Mutex
	out   io.Writer

	mu              sync.Mutex
	endpoint        string
	protocolVersion string
	inflight        map[string]context.CancelFunc
}

type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
}

func (p *proxy) serve(ctx context.Context, stdin io.Reader) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	reader := bufio.NewReaderSize(stdin, 64<<10)
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		line, err := readLine(reader)
		if len(bytes.TrimSpace(line)) > 0 {
			p.handle(ctx, &wg, line)
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				// Finish answering in-flight requests; a client that wants to
				// stop sooner sends SIGTERM, which cancels ctx.
				return nil
			}
			return err
		}
	}
}

func readLine(r *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		chunk, isPrefix, err := r.ReadLine()
		line = append(line, chunk...)
		if len(line) > maxStdioMessage {
			return nil, fmt.Errorf("message exceeds %d bytes", maxStdioMessage)
		}
		if err != nil || !isPrefix {
			return line, err
		}
	}
}

func (p *proxy) handle(ctx context.Context, wg *sync.WaitGroup, line []byte) {
	var msg rpcMessage
	if err := json.Unmarshal(line, &msg); err != nil || msg.JSONRPC != "2.0" {
		p.writeError(nil, -32700, "parse error: expected one JSON-RPC 2.0 message per line")
		return
	}
	isRequest := msg.Method != "" && len(msg.ID) > 0 && string(msg.ID) != "null"
	switch {
	case msg.Method == "notifications/cancelled":
		var params struct {
			RequestID json.RawMessage `json:"requestId"`
		}
		if json.Unmarshal(msg.Params, &params) == nil {
			p.cancel(params.RequestID)
		}
		return
	case msg.Method == "":
		// Responses to server-initiated requests: the engine does not send
		// any over this stateless transport.
		return
	}
	id := normalizeID(msg.ID)
	reqCtx, cancel := context.WithCancel(ctx)
	if isRequest {
		p.mu.Lock()
		if _, busy := p.inflight[id]; busy {
			p.mu.Unlock()
			cancel()
			p.writeError(msg.ID, -32600, "a request with this id is already in progress")
			return
		}
		p.inflight[id] = cancel
		p.mu.Unlock()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer func() {
			if isRequest {
				p.mu.Lock()
				delete(p.inflight, id)
				p.mu.Unlock()
			}
			cancel()
		}()
		p.forward(reqCtx, msg, line, isRequest)
	}()
}

func normalizeID(raw json.RawMessage) string {
	var compact bytes.Buffer
	if json.Compact(&compact, raw) != nil {
		return string(raw)
	}
	return compact.String()
}

func (p *proxy) cancel(requestID json.RawMessage) {
	id := normalizeID(requestID)
	p.mu.Lock()
	cancel := p.inflight[id]
	delete(p.inflight, id)
	p.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (p *proxy) forward(ctx context.Context, msg rpcMessage, body []byte, isRequest bool) {
	fail := func(code int, message string) {
		if isRequest {
			p.writeError(msg.ID, code, message)
		} else {
			p.logger.Print(message)
		}
	}
	resp, err := p.post(ctx, msg.Method, body)
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		fail(codeEngineUnavailable, "Footbridge is not running or its local server is unavailable. Open the Footbridge app and try again.")
		return
	}
	defer resp.Body.Close()
	if ctx.Err() != nil {
		return
	}
	switch resp.StatusCode {
	case http.StatusAccepted:
		return
	case http.StatusUnauthorized:
		fail(codeUnauthorized, "Footbridge rejected the API key in FOOTBRIDGE_API_KEY. Check that this client's key has not been rotated or revoked.")
		return
	}
	mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	limited := io.LimitReader(resp.Body, maxProxyResponse+1)
	switch mediaType {
	case "application/json":
		data, err := io.ReadAll(limited)
		if err != nil {
			if ctx.Err() == nil {
				fail(codeProxyFailure, "the response from Footbridge could not be read")
			}
			return
		}
		if len(data) > maxProxyResponse {
			fail(codeProxyFailure, "the response from Footbridge exceeded the stdio size limit")
			return
		}
		if !p.emit(msg, data) && resp.StatusCode >= 400 {
			fail(codeProxyFailure, fmt.Sprintf("Footbridge returned HTTP %d", resp.StatusCode))
		}
	case "text/event-stream":
		p.relayEvents(ctx, msg, limited)
	default:
		if resp.StatusCode >= 400 {
			fail(codeProxyFailure, fmt.Sprintf("Footbridge returned HTTP %d", resp.StatusCode))
			return
		}
		if isRequest {
			fail(codeProxyFailure, "Footbridge returned an unexpected response type")
		}
	}
}

// emit writes one JSON-RPC message and reports whether it was valid.
func (p *proxy) emit(request rpcMessage, data []byte) bool {
	var compact bytes.Buffer
	if json.Compact(&compact, data) != nil {
		return false
	}
	if request.Method == "initialize" {
		var reply struct {
			Result struct {
				ProtocolVersion string `json:"protocolVersion"`
			} `json:"result"`
		}
		if json.Unmarshal(compact.Bytes(), &reply) == nil && reply.Result.ProtocolVersion != "" {
			p.mu.Lock()
			p.protocolVersion = reply.Result.ProtocolVersion
			p.mu.Unlock()
		}
	}
	p.writeLine(compact.Bytes())
	return true
}

func (p *proxy) relayEvents(ctx context.Context, request rpcMessage, body io.Reader) {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 64<<10), maxProxyResponse)
	var data []byte
	flush := func() {
		if len(data) > 0 {
			p.emit(request, data)
		}
		data = nil
	}
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case line == "":
			flush()
		case strings.HasPrefix(line, "data:"):
			if len(data) > 0 {
				data = append(data, '\n')
			}
			data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " ")...)
		}
	}
	if ctx.Err() == nil {
		flush()
	}
}

func (p *proxy) post(ctx context.Context, method string, body []byte) (*http.Response, error) {
	endpoint, err := p.currentEndpoint(false)
	if err != nil {
		return nil, err
	}
	resp, err := p.send(ctx, endpoint, method, body)
	if err == nil || ctx.Err() != nil || !refused(err) || p.fixed != "" {
		return resp, err
	}
	// The connection was refused, so the request never reached the engine
	// and it is safe to try again if the app has moved to another port.
	updated, lookupErr := p.currentEndpoint(true)
	if lookupErr != nil || updated == endpoint {
		return nil, err
	}
	return p.send(ctx, updated, method, body)
}

func (p *proxy) send(ctx context.Context, endpoint, method string, body []byte) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+p.key)
	p.mu.Lock()
	version := p.protocolVersion
	p.mu.Unlock()
	if version != "" && method != "initialize" {
		req.Header.Set("MCP-Protocol-Version", version)
	}
	return p.client.Do(req)
}

func refused(err error) bool {
	var opErr *net.OpError
	return errors.As(err, &opErr) && opErr.Op == "dial"
}

func (p *proxy) currentEndpoint(reload bool) (string, error) {
	if p.fixed != "" {
		return p.fixed, nil
	}
	p.mu.Lock()
	endpoint := p.endpoint
	p.mu.Unlock()
	if endpoint != "" && !reload {
		return endpoint, nil
	}
	data, err := os.ReadFile(filepath.Join(p.supportDir, "runtime.json"))
	if err != nil {
		return "", fmt.Errorf("find the running Footbridge app: %w", err)
	}
	var runtime struct {
		LocalURL string `json:"local_url"`
	}
	if err := json.Unmarshal(data, &runtime); err != nil {
		return "", errors.New("the Footbridge runtime file is unreadable")
	}
	if err := validateLoopbackEndpoint(runtime.LocalURL); err != nil {
		return "", err
	}
	p.mu.Lock()
	p.endpoint = runtime.LocalURL
	p.mu.Unlock()
	return runtime.LocalURL, nil
}

// validateLoopbackEndpoint keeps the API key on this Mac: the stdio proxy
// only talks to the engine's loopback listener.
func validateLoopbackEndpoint(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.User != nil {
		return errors.New("the stdio endpoint must be an http:// loopback URL")
	}
	host := u.Hostname()
	if host == "localhost" {
		return nil
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return errors.New("the stdio endpoint must be on this Mac (127.0.0.1, ::1, or localhost)")
	}
	return nil
}

func (p *proxy) writeError(id json.RawMessage, code int, message string) {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	data, _ := json.Marshal(struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Error   struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}{JSONRPC: "2.0", ID: id, Error: struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}{code, message}})
	p.writeLine(data)
}

func (p *proxy) writeLine(data []byte) {
	p.outMu.Lock()
	defer p.outMu.Unlock()
	_, _ = p.out.Write(append(data, '\n'))
}
