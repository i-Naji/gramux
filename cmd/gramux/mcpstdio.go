package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// bridge is the stdio launcher: it reads MCP messages, one JSON object per
// line, sends each to the running service's /mcp endpoint with the token,
// and writes the answers back one per line. It keeps no state of its own but
// the name of the agent's session, which lasts as long as the launcher: at
// the end it tells the service that the agent is done.
func bridge(ctx context.Context, in io.Reader, out io.Writer, url, token string) error {
	if closer, ok := in.(io.Closer); ok {
		stop := context.AfterFunc(ctx, func() { _ = closer.Close() })
		defer stop()
	}
	// Redirects are not followed, so the token goes nowhere else.
	client := &http.Client{Timeout: 31 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	session := rand.Text()
	defer func() {
		// Also when the launcher is told to stop.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		if req, err := request(ctx, http.MethodDelete, url, token, session, nil); err == nil {
			if res, err := client.Do(req); err == nil {
				_ = res.Body.Close()
			}
		}
	}()
	lines := bufio.NewScanner(in)
	lines.Buffer(make([]byte, 64<<10), 8<<20)
	type task struct {
		ctx    context.Context
		cancel context.CancelFunc
		id     json.RawMessage
		msg    []byte
	}
	queue := make(chan task, 32)
	var pending sync.Map
	var output sync.Mutex
	var writeErr error
	reply := func(id json.RawMessage, answer []byte, err error) {
		if err != nil {
			if len(id) == 0 {
				return
			}
			answer, _ = json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": -32603, "message": "gramux: " + err.Error()}})
		}
		if len(answer) == 0 {
			return
		}
		output.Lock()
		defer output.Unlock()
		if writeErr == nil {
			_, writeErr = fmt.Fprintf(out, "%s\n", bytes.TrimSpace(answer))
		}
	}
	run := func(t task) {
		defer t.cancel()
		if len(t.id) > 0 {
			defer pending.Delete(string(t.id))
		}
		body, err := forward(t.ctx, client, url, token, session, t.msg)
		if t.ctx.Err() == nil {
			reply(t.id, body, err)
		}
	}
	var workers sync.WaitGroup
	for range 8 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for t := range queue {
				run(t)
			}
		}()
	}
	for lines.Scan() {
		msg := bytes.Clone(bytes.TrimSpace(lines.Bytes()))
		if len(msg) == 0 {
			continue
		}
		var h struct {
			ID     json.RawMessage
			Method string
			Params struct{ RequestID json.RawMessage }
		}
		if json.Unmarshal(msg, &h) != nil {
			reply(json.RawMessage("null"), nil, fmt.Errorf("invalid JSON"))
			continue
		}
		if h.Method == "notifications/cancelled" {
			if stop, ok := pending.Load(string(h.Params.RequestID)); ok {
				stop.(context.CancelFunc)()
			}
			continue
		}
		sub, cancel := context.WithCancel(ctx)
		t := task{sub, cancel, h.ID, msg}
		if len(h.ID) > 0 {
			if _, exists := pending.LoadOrStore(string(h.ID), cancel); exists {
				cancel()
				reply(h.ID, nil, fmt.Errorf("duplicate request id"))
				continue
			}
		}
		if h.Method == "initialize" || h.Method == "notifications/initialized" {
			run(t)
			continue
		}
		select {
		case queue <- t:
		default:
			cancel()
			pending.Delete(string(h.ID))
			reply(h.ID, nil, fmt.Errorf("request queue full"))
		}
	}
	close(queue)
	workers.Wait()
	if writeErr != nil {
		return writeErr
	}
	return lines.Err()
}

func request(ctx context.Context, method, url, token, session string, msg []byte) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(msg))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Mcp-Session-Id", session)
	return req, nil
}

func forward(ctx context.Context, client *http.Client, url, token, session string, msg []byte) ([]byte, error) {
	req, err := request(ctx, http.MethodPost, url, token, session, msg)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(res.Body, (16<<20)+1))
	if err != nil {
		return nil, err
	}
	if len(body) > 16<<20 {
		return nil, fmt.Errorf("response exceeds 16 MiB")
	}
	switch {
	case res.StatusCode == http.StatusAccepted:
		return nil, nil
	case res.StatusCode != http.StatusOK:
		// The service says why in {"error": {"message": ...}}, such as an
		// access that expired.
		var failed struct {
			Error struct{ Message string } `json:"error"`
		}
		if json.Unmarshal(body, &failed) == nil && failed.Error.Message != "" {
			return nil, fmt.Errorf("the service answered %d: %s", res.StatusCode, failed.Error.Message)
		}
		return nil, fmt.Errorf("the service answered %d", res.StatusCode)
	case strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream"):
		// One answer per request: the data of the stream's event.
		for _, line := range strings.Split(string(body), "\n") {
			if data, ok := strings.CutPrefix(line, "data:"); ok {
				return []byte(strings.TrimSpace(data)), nil
			}
		}
		return nil, nil
	}
	return body, nil
}
