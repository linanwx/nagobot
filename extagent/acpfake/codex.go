package acpfake

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// CodexEnvVar switches a test binary into fake `codex app-server` mode.
const CodexEnvVar = "NAGOBOT_FAKE_CODEX"

// CodexStateEnvVar names a directory where the fake keeps its threads, so a
// later process can thread/resume them.
const CodexStateEnvVar = "NAGOBOT_FAKE_CODEX_STATE"

type codexFake struct {
	mu          sync.Mutex
	out         *bufio.Writer
	state       string
	model       string
	thread      string
	turns       int // turns run on this thread, across processes
	nextReq     int
	waiting     map[string]chan json.RawMessage
	interrupt   chan struct{}
	steer       chan string
	curTurn     string
	sawVersion  bool
	initialized bool
}

// CodexMain behaves like `codex app-server`: JSON-RPC without the "jsonrpc"
// field. It never returns.
func CodexMain() {
	f := &codexFake{
		out:     bufio.NewWriter(os.Stdout),
		state:   os.Getenv(CodexStateEnvVar),
		waiting: map[string]chan json.RawMessage{},
	}
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for sc.Scan() {
		var m struct {
			JSONRPC *string         `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Method  string          `json:"method"`
			Params  json.RawMessage `json:"params"`
			Result  json.RawMessage `json:"result"`
		}
		if json.Unmarshal(sc.Bytes(), &m) != nil {
			continue
		}
		if m.JSONRPC != nil {
			f.sawVersion = true
		}
		if m.Method == "" {
			f.mu.Lock()
			ch := f.waiting[string(m.ID)]
			delete(f.waiting, string(m.ID))
			f.mu.Unlock()
			if ch != nil {
				ch <- m.Result
			}
			continue
		}
		f.handle(m.ID, m.Method, m.Params)
	}
	os.Exit(0)
}

func (f *codexFake) send(v map[string]any) {
	b, _ := json.Marshal(v)
	f.mu.Lock()
	f.out.Write(append(b, '\n'))
	f.out.Flush()
	f.mu.Unlock()
}

func (f *codexFake) notify(method string, params map[string]any) {
	f.send(map[string]any{"method": method, "params": params})
}

func (f *codexFake) respond(id json.RawMessage, result any) {
	f.send(map[string]any{"id": id, "result": result})
}

func (f *codexFake) fail(id json.RawMessage, msg string) {
	f.send(map[string]any{"id": id, "error": map[string]any{"code": -32600, "message": msg}})
}

// request sends a server→client request and waits for the answer.
func (f *codexFake) request(method string, params map[string]any) json.RawMessage {
	f.mu.Lock()
	f.nextReq++
	id := fmt.Sprintf(`"srv-%d"`, f.nextReq)
	ch := make(chan json.RawMessage, 1)
	f.waiting[id] = ch
	f.mu.Unlock()
	f.send(map[string]any{"id": json.RawMessage(id), "method": method, "params": params})
	return <-ch
}

func (f *codexFake) statePath(id string) string { return filepath.Join(f.state, id+".turns") }

func (f *codexFake) log(text, mode string) {
	path := os.Getenv(LogEnvVar)
	if path == "" {
		return
	}
	lf, _ := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	b, _ := json.Marshal(map[string]string{
		"sessionId": f.thread, "text": text, "model": f.model, "mode": mode,
		"jsonrpc": fmt.Sprint(f.sawVersion), "initialized": fmt.Sprint(f.initialized),
	})
	lf.Write(append(b, '\n'))
	lf.Close()
}

func (f *codexFake) handle(id json.RawMessage, method string, params json.RawMessage) {
	var p struct {
		ThreadID       string `json:"threadId"`
		TurnID         string `json:"turnId"`
		Model          string `json:"model"`
		ApprovalPolicy string `json:"approvalPolicy"`
		Sandbox        string `json:"sandbox"`
		Input          []struct {
			Text string `json:"text"`
		} `json:"input"`
	}
	_ = json.Unmarshal(params, &p)
	switch method {
	case "initialize":
		f.respond(id, map[string]any{"userAgent": "fake-codex"})
	case "initialized":
		f.initialized = true
	case "thread/start", "thread/resume":
		if p.ApprovalPolicy != "never" || p.Sandbox != "workspace-write" {
			f.fail(id, "fake: expected approvalPolicy=never sandbox=workspace-write, got "+p.ApprovalPolicy+"/"+p.Sandbox)
			return
		}
		f.model = p.Model
		if method == "thread/resume" {
			data, err := os.ReadFile(f.statePath(p.ThreadID))
			if err != nil {
				f.fail(id, "no rollout found for thread id "+p.ThreadID)
				return
			}
			f.thread = p.ThreadID
			fmt.Sscan(string(data), &f.turns)
		} else {
			f.thread = fmt.Sprintf("thr-%d", time.Now().UnixNano())
			f.turns = 0
		}
		f.respond(id, map[string]any{"thread": map[string]any{"id": f.thread}, "model": f.model})
	case "turn/steer":
		f.mu.Lock()
		ch, cur := f.steer, f.curTurn
		f.mu.Unlock()
		var sp struct {
			ExpectedTurnID string `json:"expectedTurnId"`
		}
		_ = json.Unmarshal(params, &sp)
		if ch == nil || sp.ExpectedTurnID != cur {
			f.fail(id, "no active turn matching "+sp.ExpectedTurnID)
			return
		}
		text := ""
		if len(p.Input) > 0 {
			text = p.Input[0].Text
		}
		ch <- text
		f.respond(id, map[string]any{"turnId": cur})
	case "turn/interrupt":
		f.mu.Lock()
		ch := f.interrupt
		f.mu.Unlock()
		if ch != nil {
			close(ch)
		}
		f.respond(id, map[string]any{})
	case "turn/start":
		if p.ThreadID != f.thread {
			f.fail(id, "unknown thread "+p.ThreadID)
			return
		}
		text := ""
		if len(p.Input) > 0 {
			text = p.Input[0].Text
		}
		mode := "new"
		if f.turns > 0 {
			mode = "resume"
		}
		f.log(text, mode)
		f.turns++
		if f.state != "" {
			_ = os.WriteFile(f.statePath(f.thread), []byte(fmt.Sprint(f.turns)), 0o644)
		}
		turnID := fmt.Sprintf("turn-%d", f.turns)
		f.mu.Lock()
		f.curTurn = turnID
		f.mu.Unlock()
		f.respond(id, map[string]any{"turn": map[string]any{"id": turnID, "status": "inProgress", "items": []any{}}})
		go f.runTurn(turnID, text, f.thread, f.turns)
	default:
		f.fail(id, "unknown method "+method)
	}
}

func (f *codexFake) runTurn(turnID, text, th string, k int) {
	n := func(method string, params map[string]any) {
		params["threadId"] = th
		params["turnId"] = turnID
		f.notify(method, params)
	}
	done := func(status string, errMsg string) {
		turn := map[string]any{"id": turnID, "status": status, "items": []any{}}
		if errMsg != "" {
			turn["error"] = map[string]any{"message": errMsg}
		}
		f.notify("turn/completed", map[string]any{"threadId": th, "turn": turn})
	}
	n("turn/started", map[string]any{"turn": map[string]any{"id": turnID, "status": "inProgress"}})

	switch {
	case strings.Contains(text, "SLOW"):
		ch := make(chan struct{})
		steer := make(chan string, 1)
		f.mu.Lock()
		f.interrupt, f.steer = ch, steer
		f.mu.Unlock()
		n("item/started", map[string]any{"item": map[string]any{"type": "agentMessage", "id": "m1", "text": ""}})
		for i := 0; ; i++ {
			select {
			case <-ch:
				done("interrupted", "")
				return
			case st := <-steer:
				n("item/completed", map[string]any{"item": map[string]any{"type": "agentMessage", "id": "m1", "text": "steered: " + st}})
				done("completed", "")
				return
			case <-time.After(20 * time.Millisecond):
				n("item/agentMessage/delta", map[string]any{"itemId": "m1", "delta": fmt.Sprint(i, " ")})
			}
		}
	case strings.Contains(text, "FAIL"):
		n("error", map[string]any{"error": map[string]any{"message": "simulated failure"}})
		done("failed", "simulated failure")
		return
	case strings.Contains(text, "APPROVE"):
		res := f.request("item/fileChange/requestApproval", map[string]any{"threadId": th, "turnId": turnID, "itemId": "fc1", "grantRoot": "/etc"})
		var d struct {
			Decision string `json:"decision"`
		}
		_ = json.Unmarshal(res, &d)
		n("item/completed", map[string]any{"item": map[string]any{"type": "agentMessage", "id": "m1", "text": "decision: " + d.Decision}})
		done("completed", "")
		return
	}

	first := strings.SplitN(text, "\n", 2)[0]
	n("item/started", map[string]any{"item": map[string]any{"type": "reasoning", "id": "r1", "summary": []any{}, "content": []any{}}})
	n("item/reasoning/summaryTextDelta", map[string]any{"itemId": "r1", "delta": "thinking", "summaryIndex": 0})
	n("item/started", map[string]any{"item": map[string]any{"type": "agentMessage", "id": "m1", "text": "", "phase": "commentary"}})
	n("item/agentMessage/delta", map[string]any{"itemId": "m1", "delta": "Looking."})
	n("item/completed", map[string]any{"item": map[string]any{"type": "agentMessage", "id": "m1", "text": "Looking.", "phase": "commentary"}})
	n("item/started", map[string]any{"item": map[string]any{"type": "commandExecution", "id": "c1", "command": "cat hello.txt", "status": "inProgress"}})
	n("item/completed", map[string]any{"item": map[string]any{"type": "commandExecution", "id": "c1", "command": "cat hello.txt", "status": "completed", "aggregatedOutput": "hi", "exitCode": 0}})
	n("turn/plan/updated", map[string]any{"plan": []any{map[string]any{"step": "read", "status": "completed"}}})
	last := map[string]any{"totalTokens": 35, "inputTokens": 30, "cachedInputTokens": 20, "cacheWriteInputTokens": 0, "outputTokens": 5, "reasoningOutputTokens": 2}
	total := map[string]any{"totalTokens": 35 * k, "inputTokens": 30 * k, "cachedInputTokens": 20 * k, "cacheWriteInputTokens": 0, "outputTokens": 5 * k, "reasoningOutputTokens": 2 * k}
	n("thread/tokenUsage/updated", map[string]any{"tokenUsage": map[string]any{"total": total, "last": last, "modelContextWindow": nil}})
	n("item/started", map[string]any{"item": map[string]any{"type": "agentMessage", "id": "m2", "text": "", "phase": "final_answer"}})
	n("item/agentMessage/delta", map[string]any{"itemId": "m2", "delta": "echo: " + first})
	n("item/completed", map[string]any{"item": map[string]any{"type": "agentMessage", "id": "m2", "text": "echo: " + first, "phase": "final_answer"}})
	done("completed", "")
}
