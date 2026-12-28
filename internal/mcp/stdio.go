package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// Process starts and stops a server's process. The caller supplies it, so
// the process gets clauzette's handling of child processes (a process group
// or job object, an environment without API keys).
type Process interface {
	Start(cmd *exec.Cmd) error
	// Stop ends the process and everything it started.
	Stop()
}

// maxLine bounds one message from a stdio server.
const maxLine = 16 << 20

// stdio talks to a server over its standard input and output.
type stdio struct {
	proc   Process
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stderr *tail

	wmu sync.Mutex // one message at a time on stdin

	mu      sync.Mutex
	pending map[int64]chan message
	dead    error // set when the server's output ends
	done    chan struct{}
}

// StartStdio starts cmd as an MCP server and runs the handshake.
func StartStdio(ctx context.Context, cmd *exec.Cmd, proc Process, clientVersion string) (*Client, error) {
	t := &stdio{proc: proc, cmd: cmd, stderr: &tail{max: 4096}, pending: map[int64]chan message{}, done: make(chan struct{})}
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stderr = t.stderr
	if err := proc.Start(cmd); err != nil {
		return nil, err
	}
	t.stdin = in
	go t.read(out)
	c := &Client{t: t}
	if err := c.initialize(ctx, clientVersion); err != nil {
		t.close()
		return nil, err
	}
	return c, nil
}

func (t *stdio) read(out io.Reader) {
	r := bufio.NewReaderSize(out, 64<<10)
	var err error
	for {
		var line []byte
		line, err = readLine(r)
		if err != nil {
			break
		}
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var m message
		if json.Unmarshal(line, &m) != nil {
			continue // not JSON-RPC (a server that logs to stdout); skip it
		}
		switch {
		case m.Method != "" && len(m.ID) > 0: // a request from the server
			t.write(answer(m))
		case m.Method != "": // a notification
		default:
			if id, ok := idOf(m.ID); ok {
				t.mu.Lock()
				ch := t.pending[id]
				delete(t.pending, id)
				t.mu.Unlock()
				if ch != nil {
					ch <- m
				}
			}
		}
	}
	if errors.Is(err, io.EOF) {
		err = errors.New("the server exited")
	}
	if s := strings.TrimSpace(t.stderr.String()); s != "" {
		err = fmt.Errorf("%v; its last output: %s", err, s)
	}
	t.mu.Lock()
	t.dead = err
	t.mu.Unlock()
	close(t.done)
}

// readLine reads one line of at most maxLine bytes.
func readLine(r *bufio.Reader) ([]byte, error) {
	var buf []byte
	for {
		part, isPrefix, err := r.ReadLine()
		if err != nil {
			return nil, err
		}
		buf = append(buf, part...)
		if len(buf) > maxLine {
			return nil, fmt.Errorf("a message longer than %d bytes", maxLine)
		}
		if !isPrefix {
			return buf, nil
		}
	}
}

func (t *stdio) write(b []byte) error {
	t.wmu.Lock()
	defer t.wmu.Unlock()
	_, err := t.stdin.Write(append(b, '\n'))
	return err
}

func (t *stdio) call(ctx context.Context, id int64, method string, params any) (json.RawMessage, error) {
	b, err := request(id, method, params)
	if err != nil {
		return nil, err
	}
	ch := make(chan message, 1)
	t.mu.Lock()
	if t.dead != nil {
		t.mu.Unlock()
		return nil, t.dead
	}
	t.pending[id] = ch
	t.mu.Unlock()
	forget := func() {
		t.mu.Lock()
		delete(t.pending, id)
		t.mu.Unlock()
	}
	if err := t.write(b); err != nil {
		forget()
		return nil, fmt.Errorf("sending to the server: %w", err)
	}
	select {
	case m := <-ch:
		if m.Error != nil {
			return nil, m.Error
		}
		return m.Result, nil
	case <-t.done:
		forget()
		t.mu.Lock()
		defer t.mu.Unlock()
		return nil, t.dead
	case <-ctx.Done():
		forget()
		if method != "initialize" {
			_ = t.notify(context.Background(), "notifications/cancelled", map[string]any{"requestId": id, "reason": ctx.Err().Error()})
		}
		return nil, ctx.Err()
	}
}

func (t *stdio) notify(_ context.Context, method string, params any) error {
	b, err := notification(method, params)
	if err != nil {
		return err
	}
	return t.write(b)
}

func (t *stdio) setProtocol(string) {}

// close asks the server to exit by closing its input, as the protocol
// says, and stops it if it has not exited after a moment.
func (t *stdio) close() error {
	t.wmu.Lock()
	t.stdin.Close()
	t.wmu.Unlock()
	select {
	case <-t.done:
	case <-time.After(2 * time.Second):
	}
	t.proc.Stop()
	_ = t.cmd.Wait()
	return nil
}

// Alive reports whether a stdio server is still running (always true for
// other transports).
func (c *Client) Alive() bool {
	s, ok := c.t.(*stdio)
	if !ok {
		return true
	}
	select {
	case <-s.done:
		return false
	default:
		return true
	}
}

// tail keeps the last max bytes written to it (a server's stderr, for
// error messages).
type tail struct {
	mu  sync.Mutex
	max int
	b   []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if len(t.b) > t.max {
		t.b = append([]byte(nil), t.b[len(t.b)-t.max:]...)
	}
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.Join(strings.Fields(string(t.b)), " ")
}
