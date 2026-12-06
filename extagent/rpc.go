package extagent

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/linanwx/nagobot/logger"
)

// rpcPeer is a newline-delimited JSON-RPC 2.0 connection to a child
// process's stdin/stdout, shared by the ACP and Codex app-server drivers.
// Requests from the agent are answered by onRequest (on their own
// goroutine, so a slow answer never blocks the reader); notifications go to
// onNotify in order, on the reader goroutine.
type rpcPeer struct {
	name string
	cmd  *exec.Cmd

	// omitVersion leaves "jsonrpc":"2.0" off outgoing messages; the Codex
	// app-server protocol omits it on the wire.
	omitVersion bool

	writeMu sync.Mutex
	stdin   io.WriteCloser

	nextID  atomic.Int64
	pendMu  sync.Mutex
	pending map[int64]chan rpcResponse

	onRequest func(method string, params json.RawMessage) (any, *rpcError)
	onNotify  func(method string, params json.RawMessage)

	done    chan struct{}
	exitErr error
}

type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc,omitempty"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *rpcError) Error() string {
	if len(e.Data) > 0 {
		return fmt.Sprintf("%s (code %d): %s", e.Message, e.Code, truncate(string(e.Data), 300))
	}
	return fmt.Sprintf("%s (code %d)", e.Message, e.Code)
}

type rpcResponse struct {
	result json.RawMessage
	err    error
}

// startPeer launches the process. Handlers must be set on the returned peer
// via the arguments, since the reader starts immediately.
func startPeer(name, command string, args []string, env map[string]string, dir string, omitVersion bool,
	onRequest func(string, json.RawMessage) (any, *rpcError), onNotify func(string, json.RawMessage)) (*rpcPeer, error) {
	cmd := exec.Command(command, args...)
	cmd.Dir = dir
	cmd.Env = os.Environ()
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("%s: start %s: %w", name, command, err)
	}
	p := &rpcPeer{
		name: name, cmd: cmd, omitVersion: omitVersion, stdin: stdin,
		pending: map[int64]chan rpcResponse{}, onRequest: onRequest, onNotify: onNotify,
		done: make(chan struct{}),
	}
	go p.drainStderr(stderr)
	go p.readLoop(stdout)
	return p, nil
}

func (p *rpcPeer) alive() bool {
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}

func (p *rpcPeer) close() {
	_ = p.stdin.Close()
	if p.cmd.Process != nil {
		select {
		case <-p.done:
		case <-time.After(2 * time.Second):
			_ = p.cmd.Process.Kill()
		}
	}
	<-p.done
}

func (p *rpcPeer) deadErr() error {
	if p.exitErr != nil {
		return fmt.Errorf("%s: agent process exited: %w", p.name, p.exitErr)
	}
	return fmt.Errorf("%s: agent process exited", p.name)
}

func (p *rpcPeer) call(ctx context.Context, method string, params any, out any) error {
	id, ch := p.send(method, params)
	select {
	case resp := <-ch:
		if resp.err != nil {
			return resp.err
		}
		if out != nil && len(resp.result) > 0 {
			return json.Unmarshal(resp.result, out)
		}
		return nil
	case <-p.done:
		return p.deadErr()
	case <-ctx.Done():
		p.dropPending(id)
		return ctx.Err()
	}
}

func (p *rpcPeer) send(method string, params any) (int64, chan rpcResponse) {
	id := p.nextID.Add(1)
	ch := make(chan rpcResponse, 1)
	p.pendMu.Lock()
	p.pending[id] = ch
	p.pendMu.Unlock()
	raw, _ := json.Marshal(params)
	if err := p.write(rpcMessage{ID: json.RawMessage(fmt.Sprint(id)), Method: method, Params: raw}); err != nil {
		p.dropPending(id)
		ch <- rpcResponse{err: err}
	}
	return id, ch
}

func (p *rpcPeer) notify(method string, params any) error {
	raw, _ := json.Marshal(params)
	return p.write(rpcMessage{Method: method, Params: raw})
}

func (p *rpcPeer) reply(id json.RawMessage, result any, rerr *rpcError) {
	m := rpcMessage{ID: id}
	if rerr != nil {
		m.Error = rerr
	} else {
		raw, _ := json.Marshal(result)
		m.Result = raw
	}
	if err := p.write(m); err != nil {
		logger.Warn("agent rpc reply failed", "executor", p.name, "err", err)
	}
}

func (p *rpcPeer) write(m rpcMessage) error {
	if !p.omitVersion {
		m.JSONRPC = "2.0"
	}
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	_, err = p.stdin.Write(append(b, '\n'))
	return err
}

func (p *rpcPeer) dropPending(id int64) {
	p.pendMu.Lock()
	delete(p.pending, id)
	p.pendMu.Unlock()
}

func (p *rpcPeer) readLoop(r io.Reader) {
	defer func() {
		p.exitErr = p.cmd.Wait()
		p.pendMu.Lock()
		for id, ch := range p.pending {
			ch <- rpcResponse{err: p.deadErr()}
			delete(p.pending, id)
		}
		p.pendMu.Unlock()
		close(p.done)
	}()
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 64*1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 || line[0] != '{' {
			// Some agents print banners or logs on stdout. They are not
			// protocol; skip them rather than dying on a parse error.
			if s := strings.TrimSpace(string(line)); s != "" {
				logger.Debug("agent non-protocol stdout", "executor", p.name, "line", truncate(s, 200))
			}
			continue
		}
		var m rpcMessage
		if err := json.Unmarshal(line, &m); err != nil {
			logger.Warn("agent unparseable message", "executor", p.name, "err", err, "line", truncate(string(line), 200))
			continue
		}
		switch {
		case m.Method != "" && len(m.ID) > 0:
			// The id may be a number or a string (agy sends "1"); it is
			// echoed back verbatim.
			go func(m rpcMessage) {
				res, rerr := p.onRequest(m.Method, m.Params)
				p.reply(m.ID, res, rerr)
			}(m)
		case m.Method != "":
			if p.onNotify != nil {
				p.onNotify(m.Method, m.Params)
			}
		case len(m.ID) > 0:
			var id int64
			if err := json.Unmarshal(m.ID, &id); err != nil {
				continue
			}
			p.pendMu.Lock()
			ch, ok := p.pending[id]
			delete(p.pending, id)
			p.pendMu.Unlock()
			if !ok {
				continue
			}
			if m.Error != nil {
				ch <- rpcResponse{err: m.Error}
			} else {
				ch <- rpcResponse{result: m.Result}
			}
		}
	}
	if err := sc.Err(); err != nil {
		logger.Warn("agent stdout read failed", "executor", p.name, "err", err)
	}
}

func (p *rpcPeer) drainStderr(r io.Reader) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		if s := strings.TrimSpace(sc.Text()); s != "" {
			logger.Debug("agent stderr", "executor", p.name, "line", truncate(s, 300))
		}
	}
}
