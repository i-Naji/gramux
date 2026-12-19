package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	neturl "net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/i-Naji/gramux/internal/diag"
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
	lines := bufio.NewReaderSize(in, 64<<10)
	var version atomic.Value // what initialize agreed on
	version.Store("")
	type task struct {
		ctx    context.Context
		cancel context.CancelFunc
		id     json.RawMessage
		head   head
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
		body, err := forward(t.ctx, client, url, token, session, version.Load().(string), t.id, t.head, t.msg)
		if t.head.Method == "initialize" && err == nil {
			var agreed struct {
				Result struct{ ProtocolVersion string }
			}
			if json.Unmarshal(body, &agreed) == nil {
				version.Store(agreed.Result.ProtocolVersion)
			}
		}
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
	var readErr error
	for readErr == nil {
		var line []byte
		var tooLong json.RawMessage // the id of a line that was not kept
		line, tooLong, readErr = readLine(lines)
		if tooLong != nil {
			reply(tooLong, nil, fmt.Errorf("the message is larger than %d MB; put a large file in the files folder and give its path", maxLine>>20))
			continue
		}
		msg := bytes.TrimSpace(line)
		if len(msg) == 0 {
			continue
		}
		var h head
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
		t := task{sub, cancel, h.ID, h, msg}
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
	if errors.Is(readErr, io.EOF) {
		return nil
	}
	return readErr
}

// head is what the launcher looks at in a message.
type head struct {
	ID     json.RawMessage
	Method string
	Params struct {
		RequestID json.RawMessage
		Name, URI string
		Meta      struct {
			Version string `json:"io.modelcontextprotocol/protocolVersion"`
		} `json:"_meta"`
	}
}

// maxLine is the largest message that is passed on.
const maxLine = 8 << 20

// readLine reads the next line. One that is too long is passed over, and only
// its request id is returned: null if it has none that can be told.
func readLine(in *bufio.Reader) (line []byte, tooLong json.RawMessage, err error) {
	var id idFinder
	long := false
	for {
		part, more := in.ReadSlice('\n')
		id.write(part)
		if long = long || len(line)+len(part) > maxLine+1; long {
			line = nil
		} else {
			line = append(line, part...)
		}
		if errors.Is(more, bufio.ErrBufferFull) {
			continue
		}
		if long {
			return nil, id.found(), more
		}
		return line, nil, more
	}
}

// idFinder finds the id of a JSON-RPC message that is read in pieces, without
// keeping it: the "id" of the outermost object, wherever it stands.
type idFinder struct {
	depth            int
	inString, escape bool
	isKey, isID      bool
	word, id         []byte // the key, and the id's value
}

func (f *idFinder) write(part []byte) {
	for _, c := range part {
		f.next(c)
	}
}

func (f *idFinder) next(c byte) {
	top := f.depth == 1
	if f.inString {
		switch {
		case f.escape:
			f.escape = false
		case c == '\\':
			f.escape = true
		case c == '"':
			f.inString = false
		}
		if top && f.isKey && f.inString && len(f.word) <= 2 {
			f.word = append(f.word, c)
		}
		f.keep(top, c)
		return
	}
	switch c {
	case '"':
		f.inString = true
	case '{', '[':
		f.depth++
		if f.depth == 1 {
			f.isKey = true
		}
	case '}', ']':
		f.depth--
		if top {
			f.isID = false
		}
	case ',':
		if top {
			f.isKey, f.isID, f.word = true, false, f.word[:0]
			return
		}
	case ':':
		if top && f.isKey {
			f.isKey, f.isID = false, string(f.word) == "id"
			return
		}
	}
	f.keep(top, c)
}

func (f *idFinder) keep(top bool, c byte) {
	if top && f.isID && !f.isKey && len(f.id) < 256 {
		f.id = append(f.id, c)
	}
}

func (f *idFinder) found() json.RawMessage {
	if id := bytes.TrimSpace(f.id); len(id) > 0 && json.Valid(id) {
		return id
	}
	return json.RawMessage("null")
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

// standardHeaders is the first version of the protocol whose requests repeat
// the method and the name in headers.
const standardHeaders = "2026-07-28"

// forward sends one message and returns the answer to it.
func forward(ctx context.Context, client *http.Client, url, token, session, version string, id json.RawMessage, h head, msg []byte) ([]byte, error) {
	req, err := request(ctx, http.MethodPost, url, token, session, msg)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if h.Params.Meta.Version != "" {
		version = h.Params.Meta.Version // a newer client says it with each message
	}
	if version != "" && h.Method != "initialize" {
		req.Header.Set("Mcp-Protocol-Version", version)
	}
	if version >= standardHeaders {
		req.Header.Set("Mcp-Method", h.Method)
		if name := cmp.Or(h.Params.Name, h.Params.URI); name != "" {
			req.Header.Set("Mcp-Name", name)
		}
	}
	res, err := client.Do(req)
	if err != nil {
		if diag.Refused(err) {
			return nil, fmt.Errorf("Gramux is not running at %s. Start it with gramux service start, or gramux serve in a terminal, and try again", req.URL.Host)
		}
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
	messages := [][]byte{body}
	if strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") {
		messages = events(body)
	}
	for _, m := range messages {
		if answer := answerTo(id, m); answer != nil {
			return answer, nil
		}
	}
	switch {
	case res.StatusCode != http.StatusOK && res.StatusCode != http.StatusAccepted:
		// The service says why in {"error": {"message": ...}}, such as an
		// access that expired.
		var failed struct {
			Error struct{ Message string } `json:"error"`
		}
		if json.Unmarshal(body, &failed) == nil && failed.Error.Message != "" {
			if res.StatusCode == http.StatusUnauthorized && !strings.Contains(failed.Error.Message, "expired") {
				return nil, fmt.Errorf("the service answered %d: %s. The running service does not know this agent's token: it may run another configuration than the one that made it, or the access was revoked", res.StatusCode, failed.Error.Message)
			}
			return nil, fmt.Errorf("the service answered %d: %s", res.StatusCode, failed.Error.Message)
		}
		return nil, fmt.Errorf("the service answered %d", res.StatusCode)
	case len(id) > 0:
		return nil, errors.New("the service gave no answer to this request")
	}
	return nil, nil // a notification has none
}

// answerTo is m if it is the JSON-RPC answer to a request, also an error with
// any HTTP status. An error from before the service knew the id gets it here, or
// the client would wait for ever.
func answerTo(id json.RawMessage, m []byte) []byte {
	var a struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Result  json.RawMessage `json:"result"`
		Error   json.RawMessage `json:"error"`
	}
	if len(id) == 0 || json.Unmarshal(m, &a) != nil || a.JSONRPC == "" || a.Result == nil && a.Error == nil {
		return nil
	}
	if bytes.Equal(a.ID, id) {
		return m
	}
	if a.Error != nil && (a.ID == nil || string(a.ID) == "null") {
		out, _ := json.Marshal(map[string]any{"jsonrpc": a.JSONRPC, "id": id, "error": a.Error})
		return out
	}
	return nil
}

// events are the messages of an event stream.
func events(body []byte) (out [][]byte) {
	var data [][]byte
	end := func() {
		if len(data) > 0 {
			out, data = append(out, bytes.Join(data, []byte("\n"))), nil
		}
	}
	for line := range bytes.SplitSeq(body, []byte("\n")) {
		line = bytes.TrimSuffix(line, []byte("\r"))
		if d, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			data = append(data, bytes.TrimPrefix(d, []byte(" ")))
		} else if len(line) == 0 {
			end()
		}
	}
	end()
	return out
}

func (c *cli) bridgeCmd(ctx context.Context, args []string) error {
	fs := c.flags("mcp", c.errOut) // stdout carries the protocol
	url := fs.String("url", "http://127.0.0.1:8787/mcp", "the running service's MCP endpoint")
	tokenFile := fs.String("token-file", "", "file holding the caller token")
	account := fs.String("account", "", "keep the agent to this account; otherwise multi-account calls must name one")
	tools := fs.String("tools", "", "sets and names of the tools to offer, such as core,bots or all; the everyday ones by default")
	if done, err := parse(fs, args); done {
		return err
	}
	to, err := neturl.Parse(*url)
	if err != nil {
		return err
	}
	if to.Scheme != "http" && to.Scheme != "https" {
		return fmt.Errorf("--url %q: want an http:// or https:// address", *url)
	}
	q := to.Query()
	for name, v := range map[string]string{"tools": *tools, "account": *account} {
		if v != "" {
			q.Set(name, v)
		}
	}
	to.RawQuery = q.Encode()
	token, err := c.tokenFrom(*tokenFile)
	if err != nil {
		return err
	}
	if token == "" {
		return errors.New("mcp needs a token: --token-file FILE or GRAMUX_TOKEN")
	}
	return bridge(ctx, c.in, c.out, to.String(), token)
}
