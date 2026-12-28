package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/abezemskij/clauzette/internal/session"
	"github.com/abezemskij/clauzette/internal/textutil"
)

// The page draws the conversation so far from GET /api/history when it
// opens and when the session changes, so a message sent yesterday is still
// on screen after a reload, a pod restart or a /load. The record stream only
// holds what happened since the server started (and only the last records).

const (
	historyMax     = 400  // the newest entries sent; older ones are only counted
	historyResult  = 4000 // characters of a tool result
	historyArgs    = 300  // characters of a tool call's arguments
	historyHarness = 300  // characters of a harness note
)

// historyEntry is one item as the page draws it.
type historyEntry struct {
	Role   string    `json:"role"` // you, reply, tool, result, note
	Text   string    `json:"text,omitempty"`
	Tool   string    `json:"tool,omitempty"`
	Error  bool      `json:"error,omitempty"`
	Images int       `json:"images,omitempty"`
	Model  string    `json:"model,omitempty"`
	Time   time.Time `json:"time"`
}

// handleHistory returns the current session's transcript up to the latest
// turn and the record number to stream from: the records from there on
// carry the latest turn itself. It reads the saved session file, not the live
// session: the agent writes the file after every step (atomically, by
// rename), so reading it never races a running turn. The step in progress
// arrives on the stream.
func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request) {
	var id string
	if err := s.onLoop(r.Context(), func() { id = s.c.Agent().Session().ID }); err != nil {
		return
	}
	seq, at := s.latestTurn(id)
	out := map[string]any{"session": id, "seq": seq, "boot": s.boot, "entries": []historyEntry{}, "dropped": 0}
	if store := s.opt.Deps.Store; store != nil {
		// A session not saved yet has no messages; any other load error
		// leaves the page with what the stream shows.
		if sess, err := store.Load(id); err == nil {
			out["entries"], out["dropped"] = historyBefore(sess.Transcript, at)
		}
	}
	writeJSON(w, out)
}

// latestTurn returns the record number before the latest turn of session
// id and when that turn started (zero: the records hold none of its turns).
func (s *Server) latestTurn(id string) (int64, time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.turnSession != id {
		// another session was loaded since the last turn: the records are
		// not this session's, so the file has everything up to now
		s.turnSession, s.turnSeq, s.turnAt = id, s.seq, time.Time{}
	}
	return s.turnSeq, s.turnAt
}

// historyBefore is the history of the entries older than at (all of them
// when at is zero), the newest historyMax of it, and how many were left out.
func historyBefore(tr []session.Entry, at time.Time) ([]historyEntry, int) {
	if !at.IsZero() {
		for i, e := range tr {
			if !e.Time.Before(at) {
				tr = tr[:i]
				break
			}
		}
	}
	h := historyOf(tr)
	if n := len(h) - historyMax; n > 0 {
		return h[n:], n
	}
	if h == nil {
		h = []historyEntry{}
	}
	return h, 0
}

// historyOf turns transcript entries into what the page shows: the
// operator's messages, the replies, tool calls and (shortened) results,
// and notes. Thinking, image data and acknowledgements are left out.
func historyOf(tr []session.Entry) []historyEntry {
	var out []historyEntry
	note := func(e session.Entry, text string) {
		out = append(out, historyEntry{Role: "note", Text: text, Time: e.Time})
	}
	for _, e := range tr {
		switch e.Role {
		case "user":
			switch e.Kind {
			case "":
				out = append(out, historyEntry{Role: "you", Text: e.Content, Images: len(e.ImageRefs), Time: e.Time})
			case session.KindSummary:
				note(e, "the conversation before this point was compacted into a summary")
			case session.KindHarness:
				note(e, textutil.OneLine(e.Content, historyHarness))
			}
		case "assistant":
			if e.Kind == session.KindAck {
				continue
			}
			if strings.TrimSpace(e.Content) != "" {
				out = append(out, historyEntry{Role: "reply", Text: e.Content, Model: e.Model, Time: e.Time})
			}
			for _, c := range e.ToolCalls {
				args, _ := json.Marshal(c.Function.Arguments)
				out = append(out, historyEntry{Role: "tool", Tool: c.Function.Name, Text: textutil.Truncate(string(args), historyArgs), Time: e.Time})
			}
			if e.Kind == session.KindInterrupted {
				note(e, "the reply above was cut short")
			}
		case "tool":
			text := e.Content
			if e.Kind == session.KindCancelled {
				text = "not run (cancelled)"
			}
			out = append(out, historyEntry{Role: "result", Tool: e.ToolName, Text: textutil.Truncate(text, historyResult),
				Error: e.Kind == session.KindCancelled || strings.HasPrefix(text, "Error"), Time: e.Time})
		case "note":
			note(e, e.Content)
		}
	}
	return out
}
