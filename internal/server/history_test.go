package server

import (
	"strings"
	"testing"
	"time"

	"github.com/abezemskij/clauzette/internal/llm"
	"github.com/abezemskij/clauzette/internal/session"
	"github.com/abezemskij/clauzette/internal/wire"
)

func entry(at time.Time, m llm.Message, kind string) session.Entry {
	return session.Entry{Message: m, Time: at, Kind: kind}
}

func TestHistoryOf(t *testing.T) {
	t0 := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	tr := []session.Entry{
		entry(t0, llm.Message{Role: "user", Content: "fix the build", ImageRefs: []llm.Image{{Path: "a.png"}}}, ""),
		entry(t0, llm.Message{Role: "assistant", Content: "Looking.", Thinking: "secret thoughts",
			ToolCalls: []llm.ToolCall{{Function: llm.ToolCallFunction{Name: "exec_command", Arguments: map[string]any{"cmd": "go build"}}}}}, ""),
		entry(t0, llm.Message{Role: "tool", ToolName: "exec_command", Content: "Error: exit 1\n" + strings.Repeat("x", 9000)}, ""),
		entry(t0, llm.Message{Role: "tool", ToolName: "write_file"}, session.KindCancelled),
		entry(t0, llm.Message{Role: "user", Content: "summary of earlier"}, session.KindSummary),
		entry(t0, llm.Message{Role: "assistant", Content: "Understood."}, session.KindAck),
		entry(t0, llm.Message{Role: "user", Content: "see image"}, session.KindImage),
		entry(t0, llm.Message{Role: "assistant", Content: "Half a rep"}, session.KindInterrupted),
		entry(t0, llm.Message{Role: "note", Content: "model switched"}, session.KindNote),
	}
	h := historyOf(tr)
	var got []string
	for _, e := range h {
		got = append(got, e.Role+":"+e.Tool)
	}
	want := "you: reply: tool:exec_command result:exec_command result:write_file note: reply: note: note:"
	if strings.Join(got, " ") != want {
		t.Fatalf("got  %s\nwant %s", strings.Join(got, " "), want)
	}
	if h[0].Images != 1 || h[0].Text != "fix the build" || !h[0].Time.Equal(t0) {
		t.Errorf("your message: %+v", h[0])
	}
	if h[2].Text != `{"cmd":"go build"}` {
		t.Errorf("tool args: %q", h[2].Text)
	}
	if !h[3].Error || len([]rune(h[3].Text)) > historyResult+1 {
		t.Errorf("long failed result: error=%v len=%d", h[3].Error, len(h[3].Text))
	}
	if !h[4].Error || !strings.Contains(h[4].Text, "cancelled") {
		t.Errorf("cancelled call: %+v", h[4])
	}
	for _, e := range h {
		if strings.Contains(e.Text, "secret thoughts") || strings.Contains(e.Text, "Understood") {
			t.Errorf("thinking or an acknowledgement leaked: %+v", e)
		}
	}
}

func TestHistoryBefore(t *testing.T) {
	t0 := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	var tr []session.Entry
	for i := 0; i < historyMax+10; i++ {
		tr = append(tr, entry(t0.Add(time.Duration(i)*time.Second), llm.Message{Role: "user", Content: "m"}, ""))
	}
	h, dropped := historyBefore(tr, time.Time{})
	if len(h) != historyMax || dropped != 10 {
		t.Fatalf("all: %d shown, %d dropped", len(h), dropped)
	}
	h, dropped = historyBefore(tr, t0.Add(5*time.Second)) // the turn at 5s comes with the records
	if len(h) != 5 || dropped != 0 {
		t.Fatalf("before the latest turn: %d shown, %d dropped", len(h), dropped)
	}
	if h, _ := historyBefore(nil, time.Time{}); h == nil {
		t.Fatal("an empty history must be [] in JSON, not null")
	}
}

// The page replays the records from the latest turn on and draws what came
// before from the file; after a /load the records are another session's.
func TestLatestTurn(t *testing.T) {
	s := bare()
	start := time.Now()
	s.turnSession, s.turnAt = "a", start
	s.publish(wire.Record{Kind: wire.KInfo}) // start-up output
	if seq, at := s.latestTurn("a"); seq != 0 || !at.Equal(start) {
		t.Fatalf("before any turn: %d %v", seq, at)
	}
	s.mu.Lock()
	s.turnSeq, s.turnAt = s.seq, start.Add(time.Minute) // what Sent records
	s.mu.Unlock()
	s.publish(wire.Record{Kind: wire.KSent, Text: "hi"})
	if seq, _ := s.latestTurn("a"); seq != 1 {
		t.Fatalf("latest turn starts after record %d", seq)
	}
	s.publish(wire.Record{Kind: wire.KInfo}) // "session b: 3 messages"
	if seq, at := s.latestTurn("b"); seq != 3 || !at.IsZero() {
		t.Fatalf("after /load b: %d %v", seq, at)
	}
}
