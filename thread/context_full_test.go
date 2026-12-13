package thread

import (
	"context"
	"strings"
	"testing"

	"github.com/linanwx/nagobot/provider"
	"github.com/linanwx/nagobot/thread/msg"
	"github.com/linanwx/nagobot/tools"
)

// sequenceProvider answers each call with the next response and records the
// messages each request carried.
type sequenceProvider struct {
	resps []*provider.Response
	seen  [][]provider.Message
}

func (p *sequenceProvider) Chat(_ context.Context, req *provider.Request) (provider.ChatResult, error) {
	p.seen = append(p.seen, append([]provider.Message(nil), req.Messages...))
	r := p.resps[0]
	p.resps = p.resps[1:]
	return &scriptedStream{resp: r}, nil
}

func toolCallResp(id string) *provider.Response {
	return &provider.Response{ToolCalls: []provider.ToolCall{{ID: id, Type: "function", Function: provider.FunctionCall{Name: "noop", Arguments: "{}"}}}}
}

// The notice is appended once the request reaches the line — after a tool
// result as well as at turn start — and only once per turn. Nothing is dropped.
func TestRunnerContextFullNoticeOncePerTurn(t *testing.T) {
	p := &sequenceProvider{resps: []*provider.Response{toolCallResp("a"), toolCallResp("b"), {Content: "done"}}}
	big := strings.Repeat("word ", 2000)
	history := []provider.Message{provider.SystemMessage("sys"), provider.UserMessage(big)}
	budget := EstimateMessagesTokens(history) + 10 // under the line at turn start

	r := NewRunner(p, tools.NewRegistry(), nil, budget)
	fired := 0
	r.OnContextFull(func() []provider.Message {
		fired++
		return []provider.Message{provider.UserMessage("CONTEXT FULL")}
	})
	if _, err := r.RunWithMessages(context.Background(), history); err != nil {
		t.Fatal(err)
	}
	if fired != 1 {
		t.Fatalf("notice fired %d times, want 1", fired)
	}
	if last := p.seen[0][len(p.seen[0])-1]; last.Content == "CONTEXT FULL" {
		t.Fatal("notice sent before the request reached the line")
	}
	second := p.seen[1]
	if second[len(second)-1].Content != "CONTEXT FULL" {
		t.Fatal("notice not appended after the tool result that crossed the line")
	}
	if len(p.seen[2]) != len(second)+2 || p.seen[2][1].Content != big {
		t.Fatal("history was trimmed or the notice was repeated")
	}
}

// to=resume ends the turn and the next turn runs the resume task, delivered
// where the ended turn was. A silent turn stays silent.
func TestResumeWakeFollowsTheEndedTurn(t *testing.T) {
	ended := &WakeMessage{Source: msg.WakeTelegram, AgentName: "soul", Sinks: NewSinks(SessionSink{Channel: "telegram", Send: func(context.Context, string) error { return nil }})}
	w := resumeWake(ended, "finish the report", "")
	if w.Source != WakeResume || w.Message != "finish the report" || w.AgentName != "soul" || w.Sinks.IsZero() {
		t.Fatalf("resume wake = %+v", w)
	}
	if hb := resumeWake(&WakeMessage{Source: msg.WakeHeartbeat}, "x", ""); hb.Source != WakeHeartbeat {
		t.Fatalf("heartbeat continuation source = %q, want heartbeat", hb.Source)
	}

	th := &Thread{}
	th.RequestResume("finish the report")
	if !th.isHaltLoop() {
		t.Fatal("RequestResume did not end the turn")
	}
	if got := th.takeResume(); got != "finish the report" {
		t.Fatalf("takeResume = %q", got)
	}
	if th.takeResume() != "" {
		t.Fatal("resume task taken twice")
	}
}
