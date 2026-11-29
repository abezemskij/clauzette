package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/abezemskij/clauzette/internal/config"
	"github.com/abezemskij/clauzette/internal/ollama"
	"github.com/abezemskij/clauzette/internal/session"
	"github.com/abezemskij/clauzette/internal/textutil"
)

// Token counting
//
// Ollama has no tokenize endpoint, so tokens are estimated from characters.
// After every request the estimate is calibrated against the
// prompt_eval_count Ollama reports. When that count is far below the
// estimate, Ollama probably counted only the part that was not cached, and
// the sample is ignored.

func (a *Agent) msgChars(m ollama.Message) int {
	n := len(m.Content) + len(m.Thinking) + len(m.ToolName) + len(m.ToolCallID) + 16
	n += a.imagesChars(m.ImageRefs)
	for _, tc := range m.ToolCalls {
		b, _ := json.Marshal(tc)
		n += len(b)
	}
	return n
}

func (a *Agent) tokens(chars int) int { return int(float64(chars)/a.cpt) + 1 }

// UsedTokens is the context size shown to the operator: the exact
// prompt_eval_count Ollama reported for the last request when that is
// available, otherwise the local estimate.
func (a *Agent) UsedTokens() int {
	if n := a.sess.LastPromptTokens; n > 0 {
		return n
	}
	return a.ContextTokens()
}

// ModelContext is the model's native context length in tokens (0 = unknown),
// as reported by Ollama. The window (num_ctx) never exceeds it.
func (a *Agent) ModelContext() int { return a.Models.Active().Caps.NativeCtx }

// limits are the compaction thresholds in tokens for one window size.
type limits struct {
	window, compactAt, target, keepRecent, summaryChunk, reserve, reserveThinking int
}

// contextLimits computes the thresholds for a window. Fixed token values
// from the config replace their fraction; if they do not fit this window
// (e.g. compact_at_tokens above a smaller profile's window), all the
// fractions are used instead and the returned warning says why.
func contextLimits(cc config.ContextConfig, window int) (limits, string) {
	frac := func(f float64) int { return int(f * float64(window)) }
	pick := func(tokens int, f float64) int {
		if tokens > 0 {
			return tokens
		}
		return frac(f)
	}
	smaller := func(tokens int, f float64) int {
		n := frac(f)
		if tokens > 0 && (f <= 0 || tokens < n) {
			return tokens
		}
		return n
	}
	l := limits{
		window:          window,
		compactAt:       pick(cc.CompactAtTokens, cc.CompactAtFraction),
		target:          pick(cc.CompactTargetTokens, cc.CompactTargetFraction),
		keepRecent:      pick(cc.KeepRecentTokens, cc.KeepRecentFraction),
		summaryChunk:    pick(cc.SummaryChunkTokens, cc.SummaryChunkFraction),
		reserve:         smaller(cc.ReserveTokens, cc.ReserveFraction),
		reserveThinking: smaller(cc.ReserveTokensThinking, cc.ReserveThinkFraction),
	}
	if l.keepRecent < l.target && l.target < l.compactAt && l.compactAt < window && l.summaryChunk > 0 && l.summaryChunk <= window/2 {
		return l, ""
	}
	if cc.CompactAtTokens <= 0 && cc.CompactTargetTokens <= 0 && cc.KeepRecentTokens <= 0 && cc.SummaryChunkTokens <= 0 {
		// The fractions alone are inconsistent (config validation prevents
		// this); use them as they are rather than recurse.
		return l, ""
	}
	fixed := cc
	fixed.CompactAtTokens, fixed.CompactTargetTokens, fixed.KeepRecentTokens, fixed.SummaryChunkTokens = 0, 0, 0, 0
	all, _ := contextLimits(fixed, window)
	return all, fmt.Sprintf("the fixed context.*_tokens values do not fit a %s-token window (compact at %s, target %s, keep %s, summary chunk %s); using the fractions instead (compact at %s)",
		textutil.KTok(window), textutil.KTok(l.compactAt), textutil.KTok(l.target), textutil.KTok(l.keepRecent), textutil.KTok(l.summaryChunk), textutil.KTok(all.compactAt))
}

// limits are the thresholds for the active window; a warning about the
// config is shown once.
func (a *Agent) limits() limits {
	l, warning := contextLimits(a.Cfg.Context, a.Window())
	if warning != "" && warning != a.limitsWarned {
		a.limitsWarned = warning
		a.warnf("%s", warning)
	}
	return l
}

// ContextTokens estimates the size of the next request.
func (a *Agent) ContextTokens() int {
	chars := a.fixed()
	for _, m := range a.buildMessages()[1:] {
		chars += a.msgChars(m)
	}
	return a.tokens(chars)
}

// entriesChars is the size of the messages alone, without the system
// prompt and tool definitions.
func (a *Agent) entriesChars(entries []session.Entry) int {
	n := 0
	for _, e := range entries {
		n += a.msgChars(e.Message)
	}
	return n
}

func (a *Agent) entriesTokens(entries []session.Entry) int {
	chars := a.fixed()
	for _, e := range entries {
		chars += a.msgChars(e.Message)
	}
	return a.tokens(chars)
}

func (a *Agent) calibrate(sent []ollama.Message, res *ollama.Result) {
	if res == nil || res.PromptEvalCount <= 0 || len(sent) == 0 {
		return
	}
	for _, m := range sent {
		if len(m.ImageRefs) > 0 {
			return // image tokens are a guess; they would skew the text estimate
		}
	}
	chars := a.fixed()
	for _, m := range sent[1:] {
		chars += a.msgChars(m)
	}
	if float64(res.PromptEvalCount) < 0.5*float64(chars)/a.cpt {
		return // probably only the uncached part was counted
	}
	ratio := float64(chars) / float64(res.PromptEvalCount)
	cpt := 0.7*a.cpt + 0.3*ratio
	if cpt < 2 {
		cpt = 2
	}
	if cpt > 6 {
		cpt = 6
	}
	a.cpt = cpt
}

// ensureRoom compacts before a request when the context has reached the
// threshold, or when the reply might not fit in what is left of the window.
// It runs before every model call, not only between turns, because one
// large tool result can add tens of thousands of tokens at once.
func (a *Agent) ensureRoom(ctx context.Context) error {
	lim := a.limits()
	used := a.ContextTokens()
	reserve := lim.reserve
	if a.think.Load() && a.ThinkAvailable() {
		reserve = lim.reserveThinking
	}
	switch {
	case used >= lim.compactAt:
		a.info("context at ~%s tokens (threshold %s); compacting", textutil.KTok(used), textutil.KTok(lim.compactAt))
	case used+reserve > lim.window:
		a.info("context at ~%s tokens leaves less than %s for the reply; compacting", textutil.KTok(used), textutil.KTok(reserve))
	default:
		return nil
	}
	return a.Compact(ctx, 0)
}

// compactLimits returns how much of the conversation compaction keeps
// verbatim (in message tokens) and the size stage 1 alone must reach to
// avoid a summary (whole context). ratio overrides
// context.keep_recent_ratio for one compaction (/compact <percent>); 0 uses
// the config.
//
// With a ratio, the newest share stays verbatim, and the older part is
// summarised unless removing old tool output already halves it. Without
// one, the keep and target thresholds for the window apply.
func (a *Agent) compactLimits(ratio float64, l limits) (keep, target int) {
	if ratio <= 0 {
		ratio = a.Cfg.Context.KeepRecentRatio
	}
	if ratio <= 0 {
		return l.keepRecent, l.target
	}
	total := a.ContextTokens()
	msgTokens := total - a.tokens(a.fixed())
	keep = int(float64(msgTokens) * ratio)
	older := msgTokens - keep
	return keep, total - older/2
}

const summaryPreamble = "[Summary of the earlier part of this conversation, written automatically when the context was compacted. The original messages are no longer available to you.]\n\n"

const summarySystem = "You compress the history of a conversation between an operator and an AI coding agent " +
	"so that the agent can continue the work without the original messages. Be factual and specific. " +
	"Keep exact file paths, names, versions, commands and error messages. Never invent anything."

const summaryInstructions = `Write a summary of the conversation above for the agent to continue from. Use these sections and skip any that would be empty:

## Goal
## Decisions and reasons
## Files (path: current state, what was changed)
## Commands and results that matter
## Open tasks and next steps
## Operator preferences and constraints

Use at most about 1500 words. Write only the summary.`

// Compact shrinks the working context in one step, because every change to
// earlier history makes Ollama re-read the whole prompt (with a hybrid
// model like Qwen3.8 possibly from the very start).
//
// Stage 1 removes old tool output and large tool-call arguments (file
// contents) outside the recent part; the model can always re-read a file.
// If that is not enough, stage 2 replaces the older part with a summary
// written by the model (thinking off). The recent part (see compactLimits)
// always stays verbatim. The full transcript is not touched. ratio > 0
// keeps that share of the conversation for this compaction only.
func (a *Agent) Compact(ctx context.Context, ratio float64) error {
	a.syncCPT(a.Models.Active())
	return a.compact(ctx, ratio, a.limits())
}

// compact is Compact with explicit thresholds: a model switch compacts for
// the next model's window while the current model is still loaded.
func (a *Agent) compact(ctx context.Context, ratio float64, lim limits) error {
	cc := a.Cfg.Context
	before := a.ContextTokens()
	keep, target := a.compactLimits(ratio, lim)
	msgs := a.sess.Context
	split := a.findSplit(msgs, keep)
	if split <= 0 {
		return errors.New("nothing to compact yet: all messages are within the recent part that is always kept")
	}
	older := elide(msgs[:split], cc.ElideToolResultsOver)
	recent := msgs[split:]

	candidate := make([]session.Entry, 0, len(msgs))
	candidate = append(candidate, older...)
	candidate = append(candidate, recent...)
	if a.entriesTokens(candidate) <= target {
		a.sess.Context = candidate
		a.sess.LastPromptTokens = 0 // it counted the old context; estimate until the next request
		a.sess.Compactions++
		a.sess.Note("context compacted: old tool output removed")
		a.info("compacted ~%s → ~%s tokens by removing old tool output", textutil.KTok(before), textutil.KTok(a.ContextTokens()))
		a.Save()
		a.emit(Event{Kind: EvUsage, Usage: a.Usage(nil)})
		return nil
	}

	summary, err := a.summarize(ctx, older, lim.summaryChunk)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("compaction failed: %w", err)
	}
	now := time.Now()
	next := []session.Entry{{
		Message: ollama.Message{Role: "user", Content: summaryPreamble + summary},
		Time:    now,
		Kind:    session.KindSummary,
	}}
	if len(recent) > 0 && recent[0].Role == "user" {
		next = append(next, session.Entry{
			Message: ollama.Message{Role: "assistant", Content: "Understood. I will continue from this summary."},
			Time:    now,
			Kind:    session.KindAck,
		})
	}
	next = append(next, recent...)
	a.sess.Context = next
	a.sess.LastPromptTokens = 0
	a.sess.Compactions++
	a.sess.Note(fmt.Sprintf("context compacted: %d older messages replaced by a summary", split))
	after := a.ContextTokens()
	a.info("compacted ~%s → ~%s tokens (%d older messages summarized)", textutil.KTok(before), textutil.KTok(after), split)
	switch {
	case after >= lim.compactAt:
		a.warnf("the context is still at or above the compaction threshold (~%s), so compaction will run again; keep less of it verbatim (context.keep_recent_ratio or keep_recent_fraction)", textutil.KTok(lim.compactAt))
	case ratio <= 0 && cc.KeepRecentRatio <= 0 && after > lim.target:
		a.warnf("the context is still above the compaction target (~%s); consider lowering context.keep_recent_fraction", textutil.KTok(lim.target))
	}
	a.Save()
	a.emit(Event{Kind: EvUsage, Usage: a.Usage(nil)})
	return nil
}

// findSplit returns the index where the verbatim recent part begins. It
// never splits between an assistant's tool calls and their results: the
// recent part starts at an operator message or at an assistant message.
func (a *Agent) findSplit(msgs []session.Entry, keepTokens int) int {
	acc := 0
	i := len(msgs)
	for i > 0 {
		t := a.tokens(a.msgChars(msgs[i-1].Message))
		if acc+t > keepTokens {
			break
		}
		acc += t
		i--
	}
	for i < len(msgs) && msgs[i].Role == "tool" {
		i++
	}
	if i >= len(msgs) { // the last message alone is larger than keepTokens
		i = len(msgs) - 1
		for i > 0 && msgs[i].Role == "tool" {
			i--
		}
	}
	return i
}

// elide returns copies of the entries with long tool results and long
// string arguments of tool calls replaced by short placeholders. The
// originals (shared with the transcript) are not modified.
func elide(in []session.Entry, limit int) []session.Entry {
	out := make([]session.Entry, len(in))
	for i, e := range in {
		m := e.Message
		m.Thinking = ""
		if len(m.ImageRefs) > 0 {
			m.Content = strings.TrimSpace(m.Content + "\n\n" + imagesRemoved(m.ImageRefs))
			m.ImageRefs = nil
		}
		if m.Role == "tool" && len(m.Content) > limit {
			m.Content = fmt.Sprintf("[Output of %s removed during context compaction (%d characters); run the tool again if you need it. It began with: %s]",
				m.ToolName, len(m.Content), textutil.OneLine(m.Content, 160))
		}
		if len(m.ToolCalls) > 0 {
			calls := make([]ollama.ToolCall, len(m.ToolCalls))
			for j, tc := range m.ToolCalls {
				args := make(map[string]any, len(tc.Function.Arguments))
				for key, v := range tc.Function.Arguments {
					if s, ok := v.(string); ok && len(s) > limit {
						v = fmt.Sprintf("[%d characters removed during context compaction]", len(s))
					}
					args[key] = v
				}
				calls[j] = ollama.ToolCall{ID: tc.ID, Function: ollama.ToolCallFunction{Name: tc.Function.Name, Arguments: args}}
			}
			m.ToolCalls = calls
		}
		out[i] = session.Entry{Message: m, Time: e.Time, Kind: e.Kind}
	}
	return out
}

// summarize writes the summary of the older messages. If they are too long
// for one request, they are summarized in chunks, each request carrying the
// summary so far.
func (a *Agent) summarize(ctx context.Context, older []session.Entry, chunkTokens int) (string, error) {
	chunks := a.chunkTranscript(older, chunkTokens)
	prev := ""
	for i, chunk := range chunks {
		var user strings.Builder
		if prev != "" {
			user.WriteString("Summary of the conversation so far:\n\n" + prev + "\n\n---\n\nContinuation of the conversation:\n\n")
		}
		user.WriteString(chunk)
		user.WriteString("\n\n---\n\n" + summaryInstructions)
		if prev != "" {
			user.WriteString(" Merge the earlier summary into the new one.")
		}
		label := "compacting the context"
		if len(chunks) > 1 {
			label = fmt.Sprintf("compacting the context (part %d of %d)", i+1, len(chunks))
		}
		out, err := a.complete(ctx, label, summarySystem, user.String())
		if err != nil {
			return "", err
		}
		prev = strings.TrimSpace(out)
	}
	if prev == "" {
		return "", errors.New("the model returned an empty summary")
	}
	return prev, nil
}

// complete runs a one-off request without tools and without thinking.
func (a *Agent) complete(ctx context.Context, label, system, user string) (string, error) {
	act := a.Models.Active()
	req := ollama.ChatRequest{
		Model: act.Model,
		Messages: []ollama.Message{
			{Role: "system", Content: system},
			{Role: "user", Content: user},
		},
		Think:     act.think(false),
		Options:   act.RequestOptions(), // same options, or Ollama reloads the model
		KeepAlive: act.KeepAlive,
	}
	b, err := a.backend(act)
	if err != nil {
		return "", err
	}
	a.emit(Event{Kind: EvWaiting, Text: label})
	res, err := b.ChatStream(ctx, req, nil)
	a.emit(Event{Kind: EvWaitingDone})
	if err != nil {
		return "", err
	}
	newThinkSplitter(act, req).fix(&res.Message) // leaked reasoning must not end up in a summary
	return res.Message.Content, nil
}

func (a *Agent) chunkTranscript(entries []session.Entry, chunkTokens int) []string {
	limit := int(float64(chunkTokens) * a.cpt)
	var chunks []string
	var sb strings.Builder
	for _, e := range entries {
		part := renderEntry(e)
		if len(part) > limit {
			part = textutil.TruncateMiddle(part, limit)
		}
		if sb.Len() > 0 && sb.Len()+len(part) > limit {
			chunks = append(chunks, sb.String())
			sb.Reset()
		}
		sb.WriteString(part)
	}
	if sb.Len() > 0 {
		chunks = append(chunks, sb.String())
	}
	return chunks
}

func renderEntry(e session.Entry) string {
	var sb strings.Builder
	switch {
	case e.Kind == session.KindSummary:
		sb.WriteString("EARLIER SUMMARY:\n" + strings.TrimPrefix(e.Content, summaryPreamble) + "\n\n")
	case e.Kind == session.KindAck:
		// nothing worth keeping
	case e.Kind == session.KindImage:
		sb.WriteString("IMAGES SHOWN TO THE AGENT:\n" + e.Content + "\n\n")
	case e.Role == "user":
		sb.WriteString("OPERATOR:\n" + e.Content + "\n\n")
	case e.Role == "assistant":
		if strings.TrimSpace(e.Content) != "" {
			sb.WriteString("AGENT:\n" + textutil.TruncateMiddle(e.Content, 6000) + "\n\n")
		}
		for _, tc := range e.ToolCalls {
			b, _ := json.Marshal(tc.Function.Arguments)
			fmt.Fprintf(&sb, "AGENT CALLED %s %s\n\n", tc.Function.Name, textutil.Truncate(string(b), 600))
		}
	case e.Role == "tool":
		fmt.Fprintf(&sb, "RESULT OF %s:\n%s\n\n", e.ToolName, textutil.TruncateMiddle(e.Content, 1500))
	}
	return sb.String()
}

// ContextReport describes the context for the /context command.
func (a *Agent) ContextReport() string {
	type stat struct{ n, chars int }
	stats := map[string]*stat{}
	images, imageTokens := 0, 0
	for _, m := range a.buildMessages()[1:] {
		s := stats[m.Role]
		if s == nil {
			s = &stat{}
			stats[m.Role] = s
		}
		s.n++
		s.chars += a.msgChars(m)
		images += len(m.ImageRefs)
		for _, img := range m.ImageRefs {
			imageTokens += a.imageTokens(img)
		}
	}
	cc := a.Cfg.Context
	act := a.Models.Active()
	lim, warning := contextLimits(cc, act.NumCtx)
	used := a.ContextTokens()
	var sb strings.Builder
	fmt.Fprintf(&sb, "Context: ~%s of %s tokens (%.0f%%) · %s (profile %s)%s\n", textutil.KTok(used), textutil.KTok(lim.window), 100*float64(used)/float64(lim.window),
		act.Model, act.Profile, map[bool]string{true: " · chat only, no tools", false: ""}[act.ChatOnly()])
	if n := a.ModelContext(); n > 0 {
		if lim.window < n {
			fmt.Fprintf(&sb, "  model supports up to %s tokens; num_ctx caps this session at %s\n", textutil.KTok(n), textutil.KTok(lim.window))
		} else {
			fmt.Fprintf(&sb, "  model supports up to %s tokens (fully used)\n", textutil.KTok(n))
		}
	}
	if warning != "" {
		fmt.Fprintf(&sb, "  note: %s\n", warning)
	}
	fixedLabel := "system prompt + tool definitions"
	if act.ChatOnly() {
		fixedLabel = "system prompt (no tools)        "
	}
	fmt.Fprintf(&sb, "  %s  ~%s\n", fixedLabel, textutil.KTok(a.tokens(a.fixed())))
	for _, role := range []string{"user", "assistant", "tool"} {
		if s := stats[role]; s != nil {
			fmt.Fprintf(&sb, "  %-9s %4d message(s)          ~%s\n", role, s.n, textutil.KTok(a.tokens(s.chars)))
		}
	}
	if images > 0 {
		fmt.Fprintf(&sb, "  images    %4d                   ~%s (included above)%s\n", images, textutil.KTok(imageTokens),
			map[bool]string{true: "", false: "; this model cannot see them, so they are not sent"}[act.Caps.Vision])
	}
	if r := cc.KeepRecentRatio; r > 0 {
		fmt.Fprintf(&sb, "Compaction at ~%s keeps the newest %.0f%% of the conversation verbatim; the older part loses old tool output and is summarised unless that halves it. Compactions so far: %d.\n",
			textutil.KTok(lim.compactAt), r*100, a.sess.Compactions)
	} else {
		fmt.Fprintf(&sb, "Compaction at ~%s, down to ~%s, keeping the last ~%s verbatim. Compactions so far: %d.\n",
			textutil.KTok(lim.compactAt), textutil.KTok(lim.target), textutil.KTok(lim.keepRecent), a.sess.Compactions)
	}
	if keep, _ := a.compactLimits(0, lim); len(a.sess.Context) > 0 {
		split := a.findSplit(a.sess.Context, keep)
		if split <= 0 {
			sb.WriteString("Compacting now would change nothing: everything is in the recent part.\n")
		} else {
			older := a.tokens(a.entriesChars(a.sess.Context[:split]))
			recent := a.tokens(a.entriesChars(a.sess.Context[split:]))
			fmt.Fprintf(&sb, "Compacting now would keep the newest %d of %d messages verbatim (~%s) and shrink or summarise the older %d (~%s); /compact <percent> summarises a different share once.\n",
				len(a.sess.Context)-split, len(a.sess.Context), textutil.KTok(recent), split, textutil.KTok(older))
		}
	}
	fmt.Fprintf(&sb, "Last request: prompt_eval_count=%d, eval_count=%d. Estimates use %.2f characters per token.\n",
		a.sess.LastPromptTokens, a.sess.LastEvalTokens, a.cpt)
	fmt.Fprintf(&sb, "Full transcript: %d entries (kept in the session file, never compacted).", len(a.sess.Transcript))
	return sb.String()
}
