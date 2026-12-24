package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

// validateMCPURL allows https:// anywhere and http:// only for loopback hosts.
func validateMCPURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return errors.New("invalid MCP server URL")
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return nil
	case "http":
		host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
		if host == "localhost" {
			return nil
		}
		if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
			return nil
		}
		return errors.New("MCP server URL must use https:// (http:// is allowed only for localhost, 127.0.0.1, or ::1)")
	default:
		return errors.New("MCP server URL must start with https:// or loopback http://")
	}
}

// httpMCPClient talks to a Streamable HTTP MCP server using JSON or SSE responses.
// Redirects are refused so custom auth headers never leave the configured origin.
type httpMCPClient struct {
	name     string
	endpoint string
	headers  map[string]string
	client   *http.Client

	mu         sync.Mutex
	sessionID  string
	lastID     int
	closed     bool
	lastErrMsg string
}

func newHTTPMCPClient(name string, m mcpServer) (*httpMCPClient, error) {
	if err := validateMCPURL(m.URL); err != nil {
		return nil, err
	}
	expanded := make(map[string]string, len(m.Headers))
	for k, v := range m.Headers {
		expanded[k] = os.ExpandEnv(v)
	}
	return &httpMCPClient{
		name:     name,
		endpoint: strings.TrimSpace(m.URL),
		headers:  expanded,
		client: &http.Client{
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

func (c *httpMCPClient) alive() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.closed
}

func (c *httpMCPClient) close() {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	c.client.CloseIdleConnections()
}

func (c *httpMCPClient) lastErr() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastErrMsg
}

func (c *httpMCPClient) setLastErr(msg string) {
	c.mu.Lock()
	c.lastErrMsg = msg
	c.mu.Unlock()
}

func (c *httpMCPClient) doPost(ctx context.Context, payload []byte) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, "POST", c.endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range c.headers {
		req.Header.Set(k, v)
	}
	c.mu.Lock()
	sid := c.sessionID
	c.mu.Unlock()
	if sid != "" {
		req.Header.Set("Mcp-Session-Id", sid)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	if nextSID := strings.TrimSpace(resp.Header.Get("Mcp-Session-Id")); nextSID != "" {
		c.mu.Lock()
		c.sessionID = nextSID
		c.mu.Unlock()
	}
	return resp, nil
}

func (c *httpMCPClient) notify(method string, params object, wait time.Duration) {
	msg := object{"jsonrpc": "2.0", "method": method}
	if params != nil {
		msg["params"] = params
	}
	payload, _ := json.Marshal(msg)
	ctx, cancel := context.WithTimeout(context.Background(), min(wait, 5*time.Second))
	defer cancel()
	resp, err := c.doPost(ctx, payload)
	if err == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
	}
}

func (c *httpMCPClient) call(method string, params object, wait time.Duration) (json.RawMessage, error) {
	if !c.alive() {
		return nil, fmt.Errorf("%s is connecting again or was stopped, so the tool was not called. Try again", c.name)
	}
	c.mu.Lock()
	c.lastID++
	id := c.lastID
	c.mu.Unlock()

	msg := object{"jsonrpc": "2.0", "id": id, "method": method}
	if params != nil {
		msg["params"] = params
	}
	payload, _ := json.Marshal(msg)
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()

	lost := func(err error) (json.RawMessage, error) {
		var op *net.OpError
		var in *url.Error
		if errors.As(err, &in) {
			err = in.Err // without the address, which can have a key in it
		}
		switch {
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			err = fmt.Errorf("%s did not answer within %.0f seconds. It may have done part of the work", c.name, wait.Seconds())
		case errors.As(err, &op) && op.Op == "dial":
			err = fmt.Errorf("%s is not reachable: %w", c.name, err)
		case method == "tools/call":
			err = fmt.Errorf("lost the connection to %s (%w). It may have done part of the work", c.name, err)
		}
		c.setLastErr(err.Error())
		return nil, err
	}
	resp, err := c.doPost(ctx, payload)
	if err != nil {
		return lost(err)
	}
	defer resp.Body.Close()

	sse := strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream")
	body, err := io.ReadAll(io.LimitReader(resp.Body, 20<<20))
	if err != nil && resp.StatusCode < 300 {
		if !sse {
			return lost(err)
		}
		if _, missing := parseSSEResponse(body, id); missing != nil { // else the answer came before the stream broke
			return lost(err)
		}
	}
	if resp.StatusCode >= 300 {
		msg := fmt.Sprintf("%s returned HTTP %d", c.name, resp.StatusCode)
		if resp.StatusCode >= 300 && resp.StatusCode < 400 {
			msg = fmt.Sprintf("%s refused redirect (HTTP %d)", c.name, resp.StatusCode)
		}
		inSession := resp.Request.Header.Get("Mcp-Session-Id") != ""
		text := strings.ToLower(string(body))
		switch {
		case resp.StatusCode == 404 && !inSession:
			msg += ". Check its url in ~/.geminipc.json"
		case !inSession || method != "tools/call":
		case resp.StatusCode == 404,
			// MCP asks for 404, but servers made after the example of the TypeScript SDK say this
			resp.StatusCode == 400 && (strings.Contains(text, "session") || strings.Contains(text, "not initialized")):
			c.close() // so that the next call starts a new session
			msg = fmt.Sprintf("%s no longer knows this session (HTTP %d), probably because it was restarted. The call was not repeated. geminipc connects again on the next call", c.name, resp.StatusCode)
		}
		c.setLastErr(msg)
		return nil, errors.New(msg)
	}

	var env mcpMessage
	if sse {
		env, err = parseSSEResponse(body, id)
	} else {
		err = json.Unmarshal(body, &env)
	}
	if err != nil {
		msg := fmt.Sprintf("%s sent an invalid response: %v", c.name, err)
		c.setLastErr(msg)
		return nil, errors.New(msg)
	}
	if env.Error != nil {
		return nil, errors.New(env.Error.Message)
	}
	return env.Result, nil
}

// parseSSEResponse scans SSE data events and returns the JSON-RPC message matching id.
func parseSSEResponse(body []byte, wantID int) (mcpMessage, error) {
	scanner := bufio.NewScanner(bytes.NewReader(body))
	scanner.Buffer(nil, 20<<20)
	var dataLines []string
	check := func() (mcpMessage, bool) {
		if len(dataLines) == 0 {
			return mcpMessage{}, false
		}
		joined := strings.Join(dataLines, "\n")
		dataLines = dataLines[:0]
		var m mcpMessage
		if json.Unmarshal([]byte(joined), &m) != nil || m.Method != "" {
			return mcpMessage{}, false
		}
		var id int
		if json.Unmarshal(m.ID, &id) == nil && id == wantID {
			return m, true
		}
		return mcpMessage{}, false
	}
	for scanner.Scan() {
		line := strings.TrimSuffix(scanner.Text(), "\r")
		if line == "" {
			if m, ok := check(); ok {
				return m, nil
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		if rest, ok := strings.CutPrefix(line, "data:"); ok {
			dataLines = append(dataLines, strings.TrimPrefix(rest, " "))
		}
	}
	if m, ok := check(); ok {
		return m, nil
	}
	if err := scanner.Err(); err != nil {
		return mcpMessage{}, err
	}
	return mcpMessage{}, errors.New("event stream ended without a matching response")
}
