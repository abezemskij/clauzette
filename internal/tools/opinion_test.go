package tools

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/abezemskij/clauzette/internal/llm"
	"github.com/abezemskij/clauzette/internal/ollama"
)

// fakeAdvisor records the request and answers with a fixed reply.
type fakeAdvisor struct {
	reply string
	err   error
	wait  time.Duration
	got   llm.ChatRequest
	calls int
}

func (f *fakeAdvisor) ChatStream(ctx context.Context, req llm.ChatRequest, onDelta func(llm.Message)) (*llm.Result, error) {
	f.got, f.calls = req, f.calls+1
	if f.wait > 0 {
		select {
		case <-time.After(f.wait):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if f.err != nil {
		return nil, f.err
	}
	return &llm.Result{Message: llm.Message{Role: "assistant", Content: f.reply}, EvalCount: 42}, nil
}

func (f *fakeAdvisor) ListModels(context.Context) ([]llm.ModelInfo, error) { return nil, nil }

func runOpinion(t *testing.T, o *Opinion, args Args) (string, error) {
	t.Helper()
	act, err := o.Prepare(context.Background(), args)
	if err != nil {
		return "", err
	}
	return act.Run(context.Background())
}

func TestOpinionAsksTheAdvisorWithOnlyWhatIsSent(t *testing.T) {
	f := &fakeAdvisor{reply: "<think>hmm</think>Your plan misses the rollback.\nAdd one."}
	off := false
	o := &Opinion{Advisors: []Advisor{{Name: "gemma", Kind: "chat", Model: "gemma4:12b", Where: "http://helper:11434", Use: "broad questions", Backend: f, NumCtx: 32768, Think: &off}}}
	if !strings.Contains(o.Description(), "gemma (a chat model; broad questions)") {
		t.Fatalf("description: %s", o.Description())
	}
	out, err := runOpinion(t, o, Args{"question": "Is this migration plan sound?", "context": "Plan: drop the old table, then copy."})
	if err != nil {
		t.Fatal(err)
	}
	if f.got.Model != "gemma4:12b" || f.got.Options["num_ctx"] != 32768 || f.got.Think == nil || *f.got.Think || len(f.got.Tools) != 0 {
		t.Fatalf("request: %+v", f.got)
	}
	if len(f.got.Messages) != 2 || f.got.Messages[0].Role != "system" {
		t.Fatalf("the advisor must get a system prompt and one message, nothing of the session: %+v", f.got.Messages)
	}
	user := f.got.Messages[1].Content
	for _, want := range []string{"Is this migration plan sound?", "Plan: drop the old table", "at most about 300 words"} {
		if !strings.Contains(user, want) {
			t.Fatalf("the message lacks %q:\n%s", want, user)
		}
	}
	if strings.Contains(out, "hmm") || !strings.Contains(out, "Second opinion from gemma (gemma4:12b on http://helper:11434, independent)") ||
		!strings.Contains(out, "misses the rollback") || !strings.Contains(out, "42 tokens") || !strings.Contains(out, "to weigh rather than follow") {
		t.Fatalf("result:\n%s", out)
	}
}

func TestOpinionForms(t *testing.T) {
	f := &fakeAdvisor{}
	o := &Opinion{Advisors: []Advisor{{Name: "gemma", Kind: "chat", Model: "g", Backend: f}}}

	f.reply = "YES\nIt is reversible."
	out, err := runOpinion(t, o, Args{"question": "Ship it?", "form": "yes_no"})
	if err != nil || strings.Contains(out, "did not start") || !strings.Contains(f.got.Messages[1].Content, "exactly YES or NO") {
		t.Fatalf("yes_no: %v\n%s", err, out)
	}
	f.reply = "Probably fine."
	if out, _ := runOpinion(t, o, Args{"question": "Ship it?", "form": "yes_no"}); !strings.Contains(out, "did not start with YES or NO") {
		t.Fatalf("a yes_no answer in another form must be flagged:\n%s", out)
	}

	f.reply = "**Ollama**\nIt can swap models."
	out, err = runOpinion(t, o, Args{"question": "Which server?", "form": "choice", "choices": `["vLLM", "Ollama"]`}) // a list sent as a string
	if err != nil || strings.Contains(out, "not one of the options") || !strings.Contains(f.got.Messages[1].Content, "1. vLLM\n2. Ollama") {
		t.Fatalf("choice: %v\n%s\n%s", err, out, f.got.Messages[1].Content)
	}
	f.reply = "Neither."
	if out, _ := runOpinion(t, o, Args{"question": "Which?", "form": "choice", "choices": []any{"a", "b"}}); !strings.Contains(out, "not one of the options") {
		t.Fatalf("an answer outside the options must be flagged:\n%s", out)
	}

	f.reply = "SCORE: 4\nSolid."
	if out, _ := runOpinion(t, o, Args{"question": "Rate the plan", "form": "score"}); strings.Contains(out, "did not give") {
		t.Fatalf("score:\n%s", out)
	}

	for _, bad := range []Args{
		{"question": " "},
		{"question": "q", "form": "essay"},
		{"question": "q", "form": "choice", "choices": []any{"only one"}},
		{"question": "q", "choices": []any{"a", "b"}},
		{"question": "q", "advisor": "kev"},
	} {
		if _, err := o.Prepare(context.Background(), bad); err == nil {
			t.Fatalf("%v should be refused", bad)
		}
	}
	if f.calls != 5 {
		t.Fatalf("refused calls must not reach the advisor (calls: %d)", f.calls)
	}
}

func TestOpinionRouting(t *testing.T) {
	chat, decision := &fakeAdvisor{reply: "words"}, &fakeKev{answer: ollama.SystemOneAnswer{Type: "noul", Noul: 0.9}}
	o := &Opinion{Advisors: []Advisor{
		{Name: "gemma", Kind: "chat", Model: "g", Backend: chat},
		{Name: "kev", Kind: "decision", Model: "k", Decider: decision},
	}}
	runOpinion(t, o, Args{"question": "q", "form": "yes_no"})
	runOpinion(t, o, Args{"question": "q"})
	runOpinion(t, o, Args{"question": "q", "form": "score", "advisor": "gemma"})
	if decision.calls != 1 || chat.calls != 2 {
		t.Fatalf("a narrow question goes to the decision model, a broad one or a named advisor to its own (chat %d, decision %d)", chat.calls, decision.calls)
	}
	if o.Risk() != ReadOnly {
		t.Fatal("local advisors only: no approval needed")
	}
	o.Advisors = append(o.Advisors, Advisor{Name: "or", Kind: "chat", Model: "m", Cloud: "openrouter", Backend: chat})
	act, _ := o.Prepare(context.Background(), Args{"question": "q", "advisor": "or"})
	if o.Risk() != Write || !strings.Contains(act.Summary, "sends the question and context to openrouter") {
		t.Fatalf("a cloud advisor must make the tool ask first: %v %q", o.Risk(), act.Summary)
	}
	if _, err := (&Opinion{}).Prepare(context.Background(), Args{"question": "q"}); err == nil {
		t.Fatal("without advisors the tool must refuse")
	}
}

func TestOpinionErrorsAndTimeout(t *testing.T) {
	f := &fakeAdvisor{err: errors.New("connection refused")}
	o := &Opinion{Advisors: []Advisor{{Name: "gemma", Model: "g", Backend: f}}}
	if _, err := runOpinion(t, o, Args{"question": "q"}); err == nil || !strings.Contains(err.Error(), "asking gemma: connection refused") {
		t.Fatalf("error: %v", err)
	}
	f.err, f.reply = nil, "<think>only thinking</think>"
	if _, err := runOpinion(t, o, Args{"question": "q"}); err == nil || !strings.Contains(err.Error(), "empty answer") {
		t.Fatalf("empty answer: %v", err)
	}
	f.reply, f.wait = "late", time.Second
	o.Advisors[0].Timeout = 50 * time.Millisecond
	if _, err := runOpinion(t, o, Args{"question": "q"}); err == nil || !strings.Contains(err.Error(), "did not answer within") {
		t.Fatalf("timeout: %v", err)
	}
}

// fakeKev answers like Ollama's System One API.
type fakeKev struct {
	answer ollama.SystemOneAnswer
	got    ollama.SystemOneRequest
	calls  int
}

func (f *fakeKev) SystemOne(ctx context.Context, req ollama.SystemOneRequest) (*ollama.SystemOneResponse, error) {
	f.got, f.calls = req, f.calls+1
	r := &ollama.SystemOneResponse{Model: req.Model, Answers: map[string]ollama.SystemOneAnswer{"answer": f.answer}}
	r.Usage.InputTokens = 174
	return r, nil
}

func TestOpinionDecisionModel(t *testing.T) {
	kev, chat := &fakeKev{}, &fakeAdvisor{reply: "words"}
	o := &Opinion{Advisors: []Advisor{
		{Name: "gemma", Kind: "chat", Model: "g", Backend: chat},
		{Name: "kev", Kind: "decision", Model: "kev:9b-q4_K_M", Where: "http://helper:11434", Decider: kev},
	}}
	if !strings.Contains(o.Description(), "kev (a decision model") {
		t.Fatalf("description: %s", o.Description())
	}

	kev.answer = ollama.SystemOneAnswer{Type: "noul", Noul: 0.96}
	out, err := runOpinion(t, o, Args{"question": "Is the migration reversible?", "context": "We copy, then drop.", "form": "yes_no"})
	q := kev.got.Questions["answer"]
	if err != nil || q.Type != "noul" || q.Instructions != "Is the migration reversible?" || kev.got.State != "We copy, then drop." || kev.got.Model != "kev:9b-q4_K_M" {
		t.Fatalf("noul request: %v %+v", err, kev.got)
	}
	if !strings.Contains(out, "YES (probability of yes: 0.96)") || !strings.Contains(out, "not a checked fact") || strings.Contains(out, "undecided") {
		t.Fatalf("noul result:\n%s", out)
	}
	kev.answer.Noul = 0.55
	if out, _ := runOpinion(t, o, Args{"question": "q", "form": "yes_no"}); !strings.Contains(out, "YES") || !strings.Contains(out, "undecided") || kev.got.State != "q" {
		t.Fatalf("a near-even answer must be flagged, and an empty context sends the question as the state:\n%s", out)
	}

	kev.answer = ollama.SystemOneAnswer{Type: "choice", Choice: "2", Probabilities: map[string]float64{"1": 0.1, "2": 0.85, "none": 0.05}, Confidence: 0.7}
	out, _ = runOpinion(t, o, Args{"question": "Which server?", "form": "choice", "choices": []any{"vLLM", "Ollama"}})
	crit, _ := kev.got.Questions["answer"].Criteria.(map[string]string)
	if crit["1"] != "vLLM" || crit["2"] != "Ollama" || crit["none"] == "" {
		t.Fatalf("choice criteria must be numbered options plus none: %v", kev.got.Questions["answer"].Criteria)
	}
	if !strings.Contains(out, "Ollama (confidence 0.70)") || strings.Index(out, "0.85  Ollama") > strings.Index(out, "0.10  vLLM") || !strings.Contains(out, "0.05  none of the options") {
		t.Fatalf("choice result:\n%s", out)
	}

	kev.answer = ollama.SystemOneAnswer{Type: "score", Score: 3.2, Confidence: 0.4}
	out, _ = runOpinion(t, o, Args{"question": "Rate the plan", "form": "score"})
	if levels, _ := kev.got.Questions["answer"].Criteria.([]string); len(levels) != 5 || !strings.Contains(out, "SCORE: 4.2 of 5") {
		t.Fatalf("score: %v\n%s", kev.got.Questions["answer"].Criteria, out)
	}

	if _, err := o.Prepare(context.Background(), Args{"question": "What do you think of the design?", "advisor": "kev"}); err == nil || !strings.Contains(err.Error(), "decision model") {
		t.Fatalf("an open question to the decision model must be refused: %v", err)
	}
	if _, err := o.Prepare(context.Background(), Args{"question": "q", "form": "yes_no", "context": strings.Repeat("x", 70<<10)}); err == nil || !strings.Contains(err.Error(), "too long") {
		t.Fatalf("a context over the API's limit must be refused before sending: %v", err)
	}
	if chat.calls != 0 || kev.calls != 4 {
		t.Fatalf("narrow questions go to the decision model (chat %d, kev %d)", chat.calls, kev.calls)
	}
}

func TestOpinionOperatorChoices(t *testing.T) {
	state := t.TempDir() + "/advisors.json"
	chat, kev := &fakeAdvisor{reply: "ok"}, &fakeKev{answer: ollama.SystemOneAnswer{Type: "noul", Noul: 0.2}}
	mk := func() *Opinion {
		return &Opinion{StateFile: state, Advisors: []Advisor{
			{Name: "gemma", Kind: "chat", Model: "gemma4:12b", DefaultModel: "gemma4:12b", Backend: chat},
			{Name: "kev", Kind: "decision", Model: "kev:9b-q4_K_M", DefaultModel: "kev:9b-q4_K_M", Decider: kev},
		}}
	}
	o := mk()
	desc := o.Description()
	if err := o.SetModel("gemma", "gemma4:26b"); err != nil {
		t.Fatal(err)
	}
	if o.Description() != desc || strings.Contains(desc, "gemma4") {
		t.Fatal("the description must not name models, so a switch leaves the prompt as it was")
	}
	runOpinion(t, o, Args{"question": "q"})
	if chat.got.Model != "gemma4:26b" {
		t.Fatalf("the chosen model must be used: %s", chat.got.Model)
	}

	if err := o.SetOff("kev", true); err != nil {
		t.Fatal(err)
	}
	runOpinion(t, o, Args{"question": "q", "form": "yes_no"})
	if kev.calls != 0 || chat.calls != 2 {
		t.Fatalf("with the decision model off, a narrow question goes to the chat advisor (kev %d, chat %d)", kev.calls, chat.calls)
	}
	if _, err := o.Prepare(context.Background(), Args{"question": "q", "form": "yes_no", "advisor": "kev"}); err == nil || !strings.Contains(err.Error(), "switched advisor kev off") {
		t.Fatalf("naming an advisor that is off: %v", err)
	}

	// the choices survive a restart; an unknown advisor in the file is ignored
	p := mk()
	if err := p.LoadState(); err != nil {
		t.Fatal(err)
	}
	g, _ := p.Find("gemma")
	k, _ := p.Find("kev")
	if g.Model != "gemma4:26b" || g.Off || !k.Off || k.Model != "kev:9b-q4_K_M" {
		t.Fatalf("restored: %+v %+v", g, k)
	}
	p.SetModel("gemma", "")
	p.SetOff("kev", false)
	q := mk()
	q.LoadState()
	if a, _ := q.Find("gemma"); a.Model != "gemma4:12b" {
		t.Fatalf("reset to the config's model: %+v", a)
	}
	if err := q.SetOff("nobody", true); err == nil {
		t.Fatal("an unknown advisor must be refused")
	}

	q.SetOff("gemma", true)
	q.SetOff("kev", true)
	if _, err := q.Prepare(context.Background(), Args{"question": "q"}); err == nil || !strings.Contains(err.Error(), "switched off every advisor") {
		t.Fatalf("all off: %v", err)
	}
}

func TestOpinionModes(t *testing.T) {
	chat, kev := &fakeAdvisor{reply: "Looks risky."}, &fakeKev{answer: ollama.SystemOneAnswer{Type: "noul", Noul: 0.8}}
	o := &Opinion{StateFile: t.TempDir() + "/advisors.json", Advisors: []Advisor{
		{Name: "gemma", Kind: "chat", Model: "g", DefaultModel: "g", Backend: chat},
		{Name: "kev", Kind: "decision", Model: "k", DefaultModel: "k", Decider: kev},
	}}
	const draft = "MY-PLAN: rename, then drop later"
	sent := func() string { return chat.got.Messages[0].Content + "\n" + chat.got.Messages[1].Content }

	// auto: no draft means independent; a draft means critique
	out, _ := runOpinion(t, o, Args{"question": "Is the plan sound?", "context": "facts"})
	if strings.Contains(sent(), "draft, for you to review") || !strings.Contains(sent(), "has not told you its own view") || !strings.Contains(out, "(g on , independent)") {
		t.Fatalf("auto without a draft:\n%s\n%s", sent(), out)
	}
	out, _ = runOpinion(t, o, Args{"question": "Is the plan sound?", "context": "facts", "draft": draft})
	if !strings.Contains(sent(), draft) || !strings.Contains(sent(), "Review it") || !strings.Contains(out, "critique of your draft") {
		t.Fatalf("auto with a draft:\n%s\n%s", sent(), out)
	}
	// the agent asks for independent but sends a draft: it is held back
	out, _ = runOpinion(t, o, Args{"question": "q", "draft": draft, "mode": "independent"})
	if strings.Contains(sent(), draft) || !strings.Contains(out, "your draft was not shown") {
		t.Fatalf("independent with a draft must not show it:\n%s\n%s", sent(), out)
	}
	if _, err := o.Prepare(context.Background(), Args{"question": "q", "mode": "critique"}); err == nil {
		t.Fatal("critique without a draft must be refused")
	}
	if _, err := o.Prepare(context.Background(), Args{"question": "q", "mode": "debate"}); err == nil {
		t.Fatal("an unknown mode must be refused")
	}

	// the operator fixes independent: the agent's critique request is overridden, the draft never sent
	if err := o.SetMode("independent"); err != nil {
		t.Fatal(err)
	}
	out, _ = runOpinion(t, o, Args{"question": "q", "draft": draft, "mode": "critique"})
	if strings.Contains(sent(), draft) || !strings.Contains(out, "operator set every opinion to independent") {
		t.Fatalf("fixed independent:\n%s\n%s", sent(), out)
	}
	runOpinion(t, o, Args{"question": "Safe?", "context": "facts", "draft": draft, "form": "yes_no"})
	if strings.Contains(kev.got.State, draft) {
		t.Fatalf("the decision model must not see the draft in independent mode either: %q", kev.got.State)
	}

	// the operator fixes critique: a draft is required, and the decision model sees it too
	o.SetMode("critique")
	if _, err := o.Prepare(context.Background(), Args{"question": "q"}); err == nil || !strings.Contains(err.Error(), "send your proposed answer") {
		t.Fatalf("fixed critique without a draft: %v", err)
	}
	out, _ = runOpinion(t, o, Args{"question": "Safe?", "context": "facts", "draft": draft, "form": "yes_no"})
	if !strings.Contains(kev.got.State, draft) || !strings.Contains(out, "critique; a decision model") {
		t.Fatalf("fixed critique to the decision model: %q\n%s", kev.got.State, out)
	}

	// the setting survives a restart, and auto overrides a mode from the config
	o.SetMode("auto")
	p := &Opinion{StateFile: o.StateFile, Mode: "critique", Advisors: o.List()}
	p.LoadState()
	if p.CurrentMode() != "auto" {
		t.Fatalf("auto chosen by the operator must win over the config's critique: %s", p.CurrentMode())
	}
	if err := p.SetMode("loud"); err == nil {
		t.Fatal("an unknown mode must be refused")
	}
}

func TestOpinionDescriptionGuidesTheDecisionModel(t *testing.T) {
	o := &Opinion{Advisors: []Advisor{{Name: "gemma", Kind: "chat"}, {Name: "kev", Kind: "decision"}}}
	d := o.Description()
	for _, want := range []string{"reading the context", "not for arithmetic, finding bugs, judging risk", "ask a chat advisor those, even as yes_no"} {
		if !strings.Contains(d, want) {
			t.Fatalf("the description must tell the agent what a decision model is good for (%q):\n%s", want, d)
		}
	}
}
