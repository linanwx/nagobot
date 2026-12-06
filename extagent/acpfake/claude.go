package acpfake

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

// ClaudeEnvVar switches a test binary into fake `claude -p` mode.
const ClaudeEnvVar = "NAGOBOT_FAKE_CLAUDE"

// ClaudeMain behaves like `claude -p --output-format stream-json
// --include-partial-messages` for one prompt read from stdin, then exits.
// Prompts are logged to LogEnvVar like the ACP fake, with the session id
// taken from --session-id or --resume and the flag that carried it.
func ClaudeMain() {
	args := os.Args[1:]
	flag := func(name string) string {
		for i, a := range args {
			if a == name && i+1 < len(args) {
				return args[i+1]
			}
		}
		return ""
	}
	sid, mode := flag("--session-id"), "new"
	if r := flag("--resume"); r != "" {
		sid, mode = r, "resume"
	}
	in, _ := io.ReadAll(os.Stdin)
	text := string(in)
	if path := os.Getenv(LogEnvVar); path != "" {
		f, _ := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		b, _ := json.Marshal(map[string]string{"sessionId": sid, "text": text, "model": flag("--model"), "mode": mode, "args": strings.Join(args, " ")})
		f.Write(append(b, '\n'))
		f.Close()
	}
	out := func(v map[string]any) {
		v["session_id"] = sid
		b, _ := json.Marshal(v)
		os.Stdout.Write(append(b, '\n'))
	}
	delta := func(kind, field, s string) {
		out(map[string]any{"type": "stream_event", "event": map[string]any{"type": "content_block_delta", "delta": map[string]any{"type": kind, field: s}}})
	}
	out(map[string]any{"type": "system", "subtype": "init", "cwd": "."})

	switch {
	case strings.Contains(text, "SLOW"):
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, syscall.SIGINT)
		for i := 0; ; i++ {
			select {
			case <-sig:
				os.Exit(130)
			case <-time.After(20 * time.Millisecond):
				delta("text_delta", "text", fmt.Sprint(i, " "))
			}
		}
	case strings.Contains(text, "FAIL"):
		out(map[string]any{"type": "result", "subtype": "success", "is_error": true, "result": "simulated failure", "terminal_reason": "api_error"})
		os.Exit(1)
	}

	first := strings.SplitN(text, "\n", 2)[0]
	delta("thinking_delta", "thinking", "thinking")
	delta("text_delta", "text", "Looking. ")
	out(map[string]any{"type": "assistant", "message": map[string]any{"content": []any{
		map[string]any{"type": "text", "text": "Looking. "},
		map[string]any{"type": "tool_use", "id": "tu1", "name": "Read", "input": map[string]any{"file_path": "hello.txt"}},
	}}})
	// A Task subagent's own events must not leak into the reply.
	out(map[string]any{"type": "assistant", "parent_tool_use_id": "tu9", "message": map[string]any{"content": []any{map[string]any{"type": "text", "text": "SUBAGENT"}}}})
	out(map[string]any{"type": "user", "message": map[string]any{"content": []any{
		map[string]any{"type": "tool_result", "tool_use_id": "tu1", "content": []any{map[string]any{"type": "text", "text": "1: hi"}}},
	}}})
	delta("text_delta", "text", "echo: "+first)
	out(map[string]any{"type": "result", "subtype": "success", "is_error": false, "result": "echo: " + first,
		"usage": map[string]any{"input_tokens": 10, "output_tokens": 5, "cache_read_input_tokens": 20, "cache_creation_input_tokens": 3}})
}
