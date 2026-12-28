package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"sync"
)

// maxBody bounds one HTTP answer.
const maxBody = 16 << 20

// streamHTTP is the Streamable HTTP transport: every message is a POST to
// one URL; the answer is JSON or an event stream that ends with the
// response.
type streamHTTP struct {
	url     string
	client  *http.Client
	headers map[string]string

	mu       sync.Mutex
	session  string // Mcp-Session-Id, if the server gave one
	protocol string
}

// DialHTTP connects to the server at url and runs the handshake. headers
// are sent with every request (an Authorization header, say).
func DialHTTP(ctx context.Context, url string, headers map[string]string, client *http.Client, clientVersion string) (*Client, error) {
	if client == nil {
		client = &http.Client{}
	}
	c := &Client{t: &streamHTTP{url: url, client: client, headers: headers}}
	if err := c.initialize(ctx, clientVersion); err != nil {
		return nil, err
	}
	return c, nil
}

func (t *streamHTTP) post(ctx context.Context, body []byte) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	t.setHeaders(req)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := t.client.Do(req)
	if err != nil {
		return nil, err
	}
	if s := resp.Header.Get("Mcp-Session-Id"); s != "" {
		t.mu.Lock()
		t.session = s
		t.mu.Unlock()
	}
	if resp.StatusCode/100 != 2 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		resp.Body.Close()
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.Join(strings.Fields(string(b)), " "))
	}
	return resp, nil
}

func (t *streamHTTP) setHeaders(req *http.Request) {
	for k, v := range t.headers {
		req.Header.Set(k, v)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.session != "" {
		req.Header.Set("Mcp-Session-Id", t.session)
	}
	if t.protocol != "" {
		req.Header.Set("MCP-Protocol-Version", t.protocol)
	}
}

func (t *streamHTTP) call(ctx context.Context, id int64, method string, params any) (json.RawMessage, error) {
	body, err := request(id, method, params)
	if err != nil {
		return nil, err
	}
	resp, err := t.post(ctx, body)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	ct, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	var m *message
	if ct == "text/event-stream" {
		m, err = t.fromStream(ctx, resp.Body, id)
	} else {
		var one message
		dec := json.NewDecoder(io.LimitReader(resp.Body, maxBody))
		if err = dec.Decode(&one); err == nil {
			m = &one
		}
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", method, err)
	}
	if m.Error != nil {
		return nil, m.Error
	}
	return m.Result, nil
}

// fromStream reads server-sent events until the response to id arrives,
// answering the server's requests on the way.
func (t *streamHTTP) fromStream(ctx context.Context, body io.Reader, id int64) (*message, error) {
	r := bufio.NewReaderSize(io.LimitReader(body, maxBody), 64<<10)
	var data []string
	for {
		line, err := readLine(r)
		if err != nil {
			if err == io.EOF {
				return nil, fmt.Errorf("the event stream ended without a response")
			}
			return nil, err
		}
		s := string(line)
		switch {
		case strings.HasPrefix(s, "data:"):
			data = append(data, strings.TrimPrefix(strings.TrimPrefix(s, "data:"), " "))
			continue
		case s != "":
			continue // event:, id:, retry: and comments
		}
		if len(data) == 0 {
			continue
		}
		var m message
		raw := strings.Join(data, "\n")
		data = nil
		if json.Unmarshal([]byte(raw), &m) != nil {
			continue
		}
		switch {
		case m.Method != "" && len(m.ID) > 0:
			if resp, err := t.post(ctx, answer(m)); err == nil {
				resp.Body.Close()
			}
		case m.Method != "":
		default:
			if got, ok := idOf(m.ID); ok && got == id {
				return &m, nil
			}
		}
	}
}

func (t *streamHTTP) notify(ctx context.Context, method string, params any) error {
	body, err := notification(method, params)
	if err != nil {
		return err
	}
	resp, err := t.post(ctx, body)
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

func (t *streamHTTP) setProtocol(v string) {
	t.mu.Lock()
	t.protocol = v
	t.mu.Unlock()
}

// close ends the server's session, if it gave one.
func (t *streamHTTP) close() error {
	t.mu.Lock()
	s := t.session
	t.mu.Unlock()
	if s == "" {
		return nil
	}
	req, err := http.NewRequest(http.MethodDelete, t.url, nil)
	if err != nil {
		return err
	}
	t.setHeaders(req)
	resp, err := t.client.Do(req)
	if err == nil {
		resp.Body.Close()
	}
	return err
}
