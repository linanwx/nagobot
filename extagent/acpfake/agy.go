package acpfake

import (
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

// AgyEnvVar switches a test binary into fake `agy -p` mode.
const AgyEnvVar = "NAGOBOT_FAKE_AGY"

// AgyMain behaves like `agy -r <id> -p=<prompt> --output-format stream-json`
// for one prompt, then exits. Shapes follow what agy 1.x printed on
// 2026-12-06. Prompts are logged to LogEnvVar with the conversation id and
// whether it was a resume.
//
// Scripts: a prompt containing SLOW streams until SIGINT, then ends with an
// interrupted result (exit 1); SLOWEARLY is interrupted before init, so no
// conversation id is reported; FAIL ends with an ERROR result; DENY ends with
// a denied write and no response. A resumed prompt after an interrupted one
// answers "steered: <prompt>". Anything else reads a file and echoes the
// first line.
func AgyMain() {
	args := os.Args[1:]
	var prompt, resume, model string
	for i, a := range args {
		switch {
		case strings.HasPrefix(a, "-p="):
			prompt = strings.TrimPrefix(a, "-p=")
		case a == "-r" && i+1 < len(args):
			resume = args[i+1]
		case a == "--model" && i+1 < len(args):
			model = args[i+1]
		}
	}
	id := resume
	if id == "" {
		id = fmt.Sprintf("conv-%d", time.Now().UnixNano())
	}
	if path := os.Getenv(LogEnvVar); path != "" {
		f, _ := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		b, _ := json.Marshal(map[string]string{"sessionId": resume, "text": prompt, "model": model, "args": strings.Join(args, " ")})
		f.Write(append(b, '\n'))
		f.Close()
	}
	out := func(v map[string]any) {
		b, _ := json.Marshal(v)
		os.Stdout.Write(append(b, '\n'))
	}
	step := func(idx int, typ, state string, extra map[string]any) {
		s := map[string]any{"conversation_id": id, "step_index": idx, "state": state, "step_type": typ}
		for k, v := range extra {
			s[k] = v
		}
		out(map[string]any{"event": "step_update", "step_update": s})
	}
	result := func(status, response, errText, finished string, extra map[string]any) {
		r := map[string]any{"conversation_id": id, "status": status, "response": response, "error": errText,
			"finished_reason": finished, "num_turns": 1,
			"usage": map[string]any{"input_tokens": 10, "output_tokens": 5, "thinking_tokens": 2, "cache_read_tokens": 20, "total_tokens": 37}}
		for k, v := range extra {
			r[k] = v
		}
		out(map[string]any{"event": "result", "result": r})
	}
	interrupted := func(convID string) {
		id = convID
		result("ERROR", "", "interrupted", "interrupted", nil)
		os.Stderr.WriteString("error: interrupted\n")
		os.Exit(1)
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)

	if strings.Contains(prompt, "SLOWEARLY") && resume == "" {
		if i := strings.LastIndex(prompt, "\n\n"); i >= 0 {
			// The task again, with the correction appended.
			out(map[string]any{"event": "init", "conversation_id": id, "init": map[string]any{"model": model}})
			result("SUCCESS", "restarted: "+prompt[i+2:], "", "", nil)
			return
		}
		<-sig
		interrupted("")
	}
	out(map[string]any{"event": "init", "conversation_id": id, "init": map[string]any{"model": model, "cwd": ".", "permission_mode": "request-review"}})
	step(0, "user_input", "DONE", nil)

	switch {
	case resume != "" && !strings.Contains(prompt, "SLOW"):
		step(1, "agent_response", "ACTIVE", map[string]any{"text_delta": "steered: " + prompt})
		step(1, "agent_response", "DONE", nil)
		result("SUCCESS", "steered: "+prompt, "", "", nil)
		return
	case strings.Contains(prompt, "SLOW"):
		step(1, "tool", "ACTIVE", map[string]any{"tool_name": "read_file", "tool_info": map[string]any{"name": "read_file", "parameters": map[string]any{"Path": "a.txt"}}})
		step(1, "tool", "DONE", map[string]any{"tool_name": "read_file", "tool_info": map[string]any{"name": "read_file", "output": "40 lines"}})
		for i := 0; ; i++ {
			select {
			case <-sig:
				interrupted(id)
			case <-time.After(20 * time.Millisecond):
				step(2, "agent_response", "ACTIVE", map[string]any{"text_delta": fmt.Sprint(i, " ")})
			}
		}
	case strings.Contains(prompt, "FAIL"):
		result("ERROR", "", "simulated failure", "error", nil)
		os.Exit(1)
	case strings.Contains(prompt, "DENY"):
		step(1, "tool", "ERROR", map[string]any{"tool_name": "write_file"})
		result("SUCCESS", "", "", "", map[string]any{"denied_actions": []any{map[string]any{"action": "write_file", "display_name": "Edit"}}})
		os.Exit(0)
	}

	first := strings.SplitN(prompt, "\n", 2)[0]
	step(1, "agent_response", "ACTIVE", map[string]any{"thinking_delta": "thinking"})
	step(1, "agent_response", "ACTIVE", map[string]any{"text_delta": "Looking. "})
	step(1, "agent_response", "DONE", nil)
	step(2, "tool", "ACTIVE", map[string]any{"tool_name": "read_file", "tool_info": map[string]any{"name": "read_file", "parameters": map[string]any{"Path": "hello.txt"}}})
	step(2, "tool", "DONE", map[string]any{"tool_name": "read_file", "tool_info": map[string]any{"name": "read_file", "output": "1 line"}})
	step(3, "agent_response", "ACTIVE", map[string]any{"text_delta": "echo: " + first})
	step(3, "agent_response", "DONE", nil)
	result("SUCCESS", "echo: "+first, "", "", nil)
}
