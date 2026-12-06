// Package acpfake is a scripted ACP agent for tests. A test binary re-execs
// itself with EnvVar set, and its TestMain calls Main, which speaks ACP on
// stdin/stdout the way the probed `agy acp` does: string ids on agent
// requests, history replay before the session/load response, and immediate
// cancellation.
package acpfake

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
)

// EnvVar switches a test binary into fake-agent mode.
const EnvVar = "NAGOBOT_FAKE_ACP"

// LogEnvVar names a file the fake appends one JSON line per prompt to:
// {"sessionId":…, "text":…, "model":…}.
const LogEnvVar = "NAGOBOT_FAKE_ACP_LOG"

type msg struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   json.RawMessage `json:"error,omitempty"`
}

type agent struct {
	wmu     sync.Mutex
	out     *bufio.Writer
	model   string
	cancel  chan struct{}
	cmu     sync.Mutex
	replies map[string]chan json.RawMessage
}

// Main runs the fake agent until stdin closes, then exits the process.
func Main() {
	a := &agent{out: bufio.NewWriter(os.Stdout), replies: map[string]chan json.RawMessage{}}
	fmt.Println("fake agent banner, not protocol") // must be skipped by the client
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 0, 1<<20), 1<<26)
	for sc.Scan() {
		var m msg
		if json.Unmarshal(sc.Bytes(), &m) != nil {
			continue
		}
		if m.Method == "" { // a reply to one of our requests
			var id string
			_ = json.Unmarshal(m.ID, &id)
			a.cmu.Lock()
			ch := a.replies[id]
			a.cmu.Unlock()
			if ch != nil {
				ch <- m.Result
			}
			continue
		}
		if len(m.ID) == 0 {
			if m.Method == "session/cancel" {
				a.cmu.Lock()
				if a.cancel != nil {
					close(a.cancel)
					a.cancel = nil
				}
				a.cmu.Unlock()
			}
			continue
		}
		go a.handle(m)
	}
	os.Exit(0)
}

func (a *agent) send(v any) {
	b, _ := json.Marshal(v)
	a.wmu.Lock()
	a.out.Write(b)
	a.out.WriteByte('\n')
	a.out.Flush()
	a.wmu.Unlock()
}

func (a *agent) result(id json.RawMessage, r any) {
	a.send(map[string]any{"jsonrpc": "2.0", "id": id, "result": r})
}

func (a *agent) update(sid string, u map[string]any) {
	a.send(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": sid, "update": u}})
}

func text(s string) map[string]any { return map[string]any{"type": "text", "text": s} }

func (a *agent) handle(m msg) {
	var p struct {
		SessionID string `json:"sessionId"`
		ModelID   string `json:"modelId"`
		Prompt    []struct {
			Text string `json:"text"`
		} `json:"prompt"`
	}
	_ = json.Unmarshal(m.Params, &p)
	switch m.Method {
	case "initialize":
		a.result(m.ID, map[string]any{"protocolVersion": 1, "agentCapabilities": map[string]any{"loadSession": true}, "authMethods": []any{}})
	case "session/new":
		a.result(m.ID, map[string]any{"sessionId": fmt.Sprintf("s-%d", time.Now().UnixNano())})
	case "session/load":
		if !strings.HasPrefix(p.SessionID, "s-") {
			a.send(map[string]any{"jsonrpc": "2.0", "id": m.ID, "error": map[string]any{"code": -32002, "message": "session not found"}})
			return
		}
		a.update(p.SessionID, map[string]any{"sessionUpdate": "user_message_chunk", "content": text("replayed")})
		a.update(p.SessionID, map[string]any{"sessionUpdate": "agent_message_chunk", "content": text("REPLAYED REPLY")})
		a.result(m.ID, map[string]any{})
	case "session/set_model":
		a.cmu.Lock()
		a.model = p.ModelID
		a.cmu.Unlock()
		a.result(m.ID, map[string]any{})
	case "session/prompt":
		var t string
		if len(p.Prompt) > 0 {
			t = p.Prompt[0].Text
		}
		if path := os.Getenv(LogEnvVar); path != "" {
			f, _ := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
			a.cmu.Lock()
			model := a.model
			a.cmu.Unlock()
			b, _ := json.Marshal(map[string]string{"sessionId": p.SessionID, "text": t, "model": model})
			f.Write(append(b, '\n'))
			f.Close()
		}
		a.prompt(m.ID, p.SessionID, t)
	default:
		a.send(map[string]any{"jsonrpc": "2.0", "id": m.ID, "error": map[string]any{"code": -32601, "message": "nope"}})
	}
}

func (a *agent) prompt(id json.RawMessage, sid, t string) {
	cancel := make(chan struct{})
	a.cmu.Lock()
	a.cancel = cancel
	a.cmu.Unlock()
	switch {
	case strings.Contains(t, "SLOW"):
		for i := 0; ; i++ {
			select {
			case <-cancel:
				a.result(id, map[string]any{"stopReason": "cancelled"})
				return
			case <-time.After(20 * time.Millisecond):
				a.update(sid, map[string]any{"sessionUpdate": "agent_message_chunk", "content": text(fmt.Sprint(i, " "))})
			}
		}
	case strings.Contains(t, "WRITE "):
		path := strings.TrimSpace(t[strings.Index(t, "WRITE ")+6:])
		if i := strings.IndexAny(path, " \n"); i >= 0 {
			path = path[:i]
		}
		ch := make(chan json.RawMessage, 1)
		a.cmu.Lock()
		a.replies["1"] = ch
		a.cmu.Unlock()
		a.send(map[string]any{"jsonrpc": "2.0", "id": "1", "method": "session/request_permission", "params": map[string]any{
			"sessionId": sid,
			"toolCall":  map[string]any{"toolCallId": "w1", "kind": "edit", "title": "File out", "locations": []any{map[string]any{"path": path}}},
			"options":   []any{map[string]any{"optionId": "allow", "kind": "allow_once"}, map[string]any{"optionId": "deny", "kind": "reject_once"}},
		}})
		var r struct {
			Outcome struct {
				OptionID string `json:"optionId"`
			} `json:"outcome"`
		}
		_ = json.Unmarshal(<-ch, &r)
		a.update(sid, map[string]any{"sessionUpdate": "agent_message_chunk", "content": text("permission:" + r.Outcome.OptionID)})
		a.result(id, map[string]any{"stopReason": "end_turn"})
	default:
		a.update(sid, map[string]any{"sessionUpdate": "available_commands_update", "availableCommands": []any{}})
		a.update(sid, map[string]any{"sessionUpdate": "agent_thought_chunk", "content": text("thinking")})
		a.update(sid, map[string]any{"sessionUpdate": "tool_call", "toolCallId": "t1", "title": "File hello.txt", "kind": "read", "status": "in_progress", "rawInput": map[string]any{"Path": "hello.txt"}})
		a.update(sid, map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "t1", "status": "completed", "content": []any{map[string]any{"type": "content", "content": text("1: hi")}}})
		a.update(sid, map[string]any{"sessionUpdate": "plan", "entries": []any{map[string]any{"content": "say hi", "status": "completed", "priority": "high"}}})
		first := strings.SplitN(t, "\n", 2)[0]
		a.update(sid, map[string]any{"sessionUpdate": "agent_message_chunk", "content": text("echo: ")})
		a.update(sid, map[string]any{"sessionUpdate": "agent_message_chunk", "content": text(first)})
		a.result(id, map[string]any{"stopReason": "end_turn", "usage": map[string]any{"inputTokens": 10, "outputTokens": 5, "cachedReadTokens": 20, "thoughtTokens": 2, "totalTokens": 35}})
	}
}
