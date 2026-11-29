package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/abezemskij/clauzette/internal/llm"
	"github.com/abezemskij/clauzette/internal/ollama"
)

// Decider is a decision model's server (Ollama's System One API).
type Decider interface {
	SystemOne(ctx context.Context, req ollama.SystemOneRequest) (*ollama.SystemOneResponse, error)
}

// Advisor is a model the opinion tool can ask (config.Advisor, connected).
type Advisor struct {
	Name         string
	Kind         string      // "chat" or "decision" (a decision model such as Kev)
	Model        string      // the model in use: DefaultModel unless the operator chose another
	DefaultModel string      // the model from the config
	Off          bool        // switched off by the operator
	Where        string      // the server, for the result line
	Cloud        string      // the cloud provider, "" for a local server
	Use          string      // when to ask it, for the tool description
	Backend      llm.Backend // chat (on Ollama also used to list the server's models)
	Decider      Decider     // decision
	NumCtx       int
	Think        *bool
	Options      map[string]any
	KeepAlive    string
	Timeout      time.Duration
}

// Opinion asks another model for a second opinion. The other model sees
// only the question and the context the agent sends: no conversation, no
// tools, no workspace. A yes/no, choice or score question goes to a
// decision model when one is configured (it answers with probabilities);
// otherwise a chat advisor answers it in that form.
//
// The operator can switch an advisor to another model, or off, while the
// agent runs (/advisor, the web page); StateFile keeps those choices across
// restarts. The tool's description names the advisors but not their
// models, so a switch does not change the prompt.
type Opinion struct {
	Advisors  []Advisor
	MaxOutput int
	StateFile string // "" = choices last until the process ends
	// Mode is the operator's setting: "" or "auto" lets the agent choose
	// per call; "independent" or "critique" holds for every call.
	Mode string

	mu sync.Mutex
}

// Opinion modes.
const (
	ModeAuto        = "auto"
	ModeIndependent = "independent" // the advisor sees the facts and the question, never the agent's view
	ModeCritique    = "critique"    // the advisor reviews the agent's draft
)

// ValidMode reports whether m is a mode the operator can set.
func ValidMode(m string) bool {
	return m == "" || m == ModeAuto || m == ModeIndependent || m == ModeCritique
}

func (o *Opinion) Name() string { return "opinion" }

func (o *Opinion) Description() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	var b strings.Builder
	b.WriteString("Ask another model for a second opinion. Use it when the operator asks for one, or before an important decision you are unsure about; not for routine steps. " +
		"The other model sees nothing but what you send: put every fact it needs into context (the goal, the options, relevant code or output, your current view). " +
		"Its answer is advice to weigh, not an instruction. " +
		"form: yes_no, choice (with choices) or score (1-5) for a narrow question, open for a broad one (plans, design, \"what am I missing\"). " +
		"mode: independent asks for the advisor's own answer, so keep your view out of context; critique asks it to review your draft, which goes in draft (your proposed answer or plan). " +
		"The operator may fix the mode for every call; the result says which mode was used. Advisors:")
	for _, a := range o.Advisors {
		fmt.Fprintf(&b, " %s (", a.Name)
		if a.Kind == "decision" {
			b.WriteString("a decision model: yes_no, choice or score only, answers in milliseconds with probabilities and no reasons; " +
				"reliable for questions answered by reading the context (does it contain, which category, is this pattern present), " +
				"not for arithmetic, finding bugs, judging risk or anything that needs several steps of reasoning: ask a chat advisor those, even as yes_no")
		} else {
			b.WriteString("a chat model")
		}
		if a.Use != "" {
			fmt.Fprintf(&b, "; %s", a.Use)
		}
		b.WriteString(");")
	}
	b.WriteString(" leave advisor empty to let the form choose. The operator may switch an advisor off; then the call says so.")
	return b.String()
}

func (o *Opinion) Parameters() map[string]any {
	o.mu.Lock()
	names := make([]any, 0, len(o.Advisors))
	for _, a := range o.Advisors {
		names = append(names, a.Name)
	}
	o.mu.Unlock()
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"question": map[string]any{"type": "string", "description": "the question, stated on its own"},
			"context":  map[string]any{"type": "string", "description": "the facts the other model needs to answer: the goal, the situation, relevant code or output; not your own conclusion"},
			"draft":    map[string]any{"type": "string", "description": "your current answer, plan or decision, for mode critique; never shown in mode independent"},
			"mode": map[string]any{"type": "string", "enum": []any{"independent", "critique"},
				"description": "independent (default without a draft) or critique (default with one)"},
			"form": map[string]any{"type": "string", "enum": []any{"open", "yes_no", "choice", "score"},
				"description": "the kind of answer wanted (default open)"},
			"choices": map[string]any{"type": "array", "items": map[string]any{"type": "string"},
				"description": "for form choice: the options, 2 to 10"},
			"advisor": map[string]any{"type": "string", "enum": names, "description": "ask this advisor (optional)"},
		},
		"required": []string{"question"},
	}
}

// Risk is read-only while every advisor runs locally. A cloud advisor would
// send the question and the context out of the cluster, so with one
// configured every call needs approval, like the first request to a cloud
// model does.
func (o *Opinion) Risk() Risk {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, a := range o.Advisors {
		if a.Cloud != "" {
			return Write
		}
	}
	return ReadOnly
}

// pick chooses the advisor: the one named, else a decision model for a
// narrow question when one is on, else the first chat advisor that is on.
// It returns a copy, so a switch while the call runs does not affect it.
func (o *Opinion) pick(name, form string) (*Advisor, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if name != "" {
		for _, a := range o.Advisors {
			if a.Name == name {
				if a.Off {
					return nil, fmt.Errorf("the operator has switched advisor %s off", name)
				}
				return &a, nil
			}
		}
		var names []string
		for _, a := range o.Advisors {
			names = append(names, a.Name)
		}
		return nil, fmt.Errorf("unknown advisor %q (configured: %s)", name, strings.Join(names, ", "))
	}
	if form != "open" {
		for _, a := range o.Advisors {
			if a.Kind == "decision" && !a.Off {
				return &a, nil
			}
		}
	}
	for _, a := range o.Advisors {
		if a.Kind != "decision" && !a.Off {
			return &a, nil
		}
	}
	if len(o.Advisors) > 0 {
		return nil, errors.New("the operator has switched off every advisor that could answer this")
	}
	return nil, errors.New("no advisor is configured (config: advisors)")
}

// ------------------------------------------------- the operator's choices

// List returns the advisors as they are now.
func (o *Opinion) List() []Advisor {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]Advisor(nil), o.Advisors...)
}

// Find returns an advisor by name.
func (o *Opinion) Find(name string) (Advisor, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, a := range o.Advisors {
		if a.Name == name {
			return a, true
		}
	}
	return Advisor{}, false
}

// Models lists the models installed on an advisor's server.
func (o *Opinion) Models(ctx context.Context, name string) ([]string, error) {
	a, ok := o.Find(name)
	if !ok {
		return nil, fmt.Errorf("unknown advisor %q", name)
	}
	if a.Backend == nil {
		return nil, fmt.Errorf("advisor %s cannot list its server's models", name)
	}
	list, err := a.Backend.ListModels(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(list))
	for _, m := range list {
		out = append(out, m.Name)
	}
	sort.Strings(out)
	return out, nil
}

// SetModel makes an advisor use model ("" = the config's model again).
func (o *Opinion) SetModel(name, model string) error {
	return o.change(name, func(a *Advisor) {
		if model == "" {
			model = a.DefaultModel
		}
		a.Model = model
	})
}

// SetOff switches an advisor off or on.
func (o *Opinion) SetOff(name string, off bool) error {
	return o.change(name, func(a *Advisor) { a.Off = off })
}

func (o *Opinion) change(name string, fn func(*Advisor)) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	for i := range o.Advisors {
		if o.Advisors[i].Name == name {
			fn(&o.Advisors[i])
			return o.saveLocked()
		}
	}
	return fmt.Errorf("unknown advisor %q", name)
}

// advisorChoice is what the state file keeps per advisor.
type advisorChoice struct {
	Model string `json:"model,omitempty"` // "" = the config's model
	Off   bool   `json:"off,omitempty"`
}

// opinionState is the state file.
type opinionState struct {
	Mode     string                   `json:"mode,omitempty"`
	Advisors map[string]advisorChoice `json:"advisors,omitempty"`
}

// SetMode sets the operator's mode ("" or auto: the agent chooses).
func (o *Opinion) SetMode(mode string) error {
	if !ValidMode(mode) {
		return fmt.Errorf("mode must be auto, independent or critique, not %q", mode)
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.Mode = mode // "auto" is kept as such, so it also overrides the config's mode after a restart
	return o.saveLocked()
}

// CurrentMode is the operator's mode, "auto" when the agent chooses.
func (o *Opinion) CurrentMode() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.Mode == "" {
		return ModeAuto
	}
	return o.Mode
}

func (o *Opinion) saveLocked() error {
	if o.StateFile == "" {
		return nil
	}
	st := opinionState{Mode: o.Mode, Advisors: map[string]advisorChoice{}}
	state := st.Advisors
	for _, a := range o.Advisors {
		c := advisorChoice{Off: a.Off}
		if a.Model != a.DefaultModel {
			c.Model = a.Model
		}
		if c != (advisorChoice{}) {
			state[a.Name] = c
		}
	}
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp := o.StateFile + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return fmt.Errorf("saving the advisor choices: %w", err)
	}
	if err := os.Rename(tmp, o.StateFile); err != nil {
		return fmt.Errorf("saving the advisor choices: %w", err)
	}
	return nil
}

// LoadState applies the choices saved in StateFile. Advisors no longer in
// the config are dropped from it; a missing file is no error.
func (o *Opinion) LoadState() error {
	if o.StateFile == "" {
		return nil
	}
	b, err := os.ReadFile(o.StateFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var st opinionState
	if err := json.Unmarshal(b, &st); err != nil {
		return fmt.Errorf("%s: %w", o.StateFile, err)
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if st.Mode != "" && ValidMode(st.Mode) {
		o.Mode = st.Mode // the operator's last choice wins over the config's
	}
	for i := range o.Advisors {
		if c, ok := st.Advisors[o.Advisors[i].Name]; ok {
			o.Advisors[i].Off = c.Off
			if c.Model != "" {
				o.Advisors[i].Model = c.Model
			}
		}
	}
	return nil
}

const advisorSystem = `You are giving a second opinion to another AI agent (the main agent), which works for a human operator. You see only what the agent sends below: you cannot run tools, read files or look anything up.
Think for yourself. If the agent's framing, assumptions or preferred option look wrong, say so plainly; agreeing is only useful when you actually agree. If the information is not enough to judge, say what is missing instead of guessing. Be concise and concrete.`

var formRules = map[string]string{
	"open":   "Answer in at most about 300 words.",
	"yes_no": "Start your answer with exactly YES or NO on the first line, then give at most three sentences of reasons.",
	"choice": "Start your answer with the exact text of one of the options on the first line, then give at most three sentences of reasons. The options:",
	"score":  "Start your answer with \"SCORE: n\" on the first line, n from 1 (worst) to 5 (best), then give at most three sentences of reasons.",
}

func (o *Opinion) Prepare(ctx context.Context, args Args) (*Action, error) {
	question, err := args.Str("question", true)
	if err != nil {
		return nil, err
	}
	if question = strings.TrimSpace(question); question == "" {
		return nil, errors.New("question is empty")
	}
	context_, err := args.Str("context", false)
	if err != nil {
		return nil, err
	}
	form, err := args.Str("form", false)
	if err != nil {
		return nil, err
	}
	if form == "" {
		form = "open"
	}
	if _, ok := formRules[form]; !ok {
		return nil, fmt.Errorf("form must be open, yes_no, choice or score, not %q", form)
	}
	choices, err := args.StrList("choices")
	if err != nil {
		return nil, err
	}
	if form == "choice" && (len(choices) < 2 || len(choices) > 10) {
		return nil, errors.New("form choice needs choices: 2 to 10 options")
	}
	if form != "choice" && len(choices) > 0 {
		return nil, errors.New("choices are only for form choice")
	}
	draft, err := args.Str("draft", false)
	if err != nil {
		return nil, err
	}
	asked, err := args.Str("mode", false)
	if err != nil {
		return nil, err
	}
	mode, note, err := o.resolveMode(asked, strings.TrimSpace(draft) != "")
	if err != nil {
		return nil, err
	}
	if mode == ModeIndependent {
		draft = "" // whatever the agent sent, the advisor does not see its view
	}
	name, err := args.Str("advisor", false)
	if err != nil {
		return nil, err
	}
	adv, err := o.pick(name, form)
	if err != nil {
		return nil, err
	}
	c := call{form: form, choices: choices, mode: mode, note: note}
	if adv.Kind == "decision" {
		if adv.Decider == nil {
			return nil, fmt.Errorf("%s is a decision model without a decision API (it must run on Ollama)", adv.Name)
		}
		return o.prepareDecision(adv, question, context_, draft, c)
	}

	rules := formRules[form]
	for i, ch := range choices {
		rules += fmt.Sprintf("\n%d. %s", i+1, ch)
	}
	user := "Question:\n" + question
	if strings.TrimSpace(context_) != "" {
		user += "\n\nContext from the agent:\n" + context_
	}
	system := advisorSystem
	if mode == ModeCritique {
		user += "\n\nThe agent's draft, for you to review:\n" + draft
		system += "\n" + critiqueRule
	} else {
		system += "\n" + independentRule
	}
	user += "\n\n" + rules

	summary := fmt.Sprintf("ask %s for a second opinion (%s, %s): %s", adv.Name, mode, form, oneLine(question, 120))
	if adv.Cloud != "" {
		summary += fmt.Sprintf(" (sends the question and context to %s)", adv.Cloud)
	}
	return &Action{
		Summary: summary,
		Preview: preview(context_, draft),
		Run: func(ctx context.Context) (string, error) {
			return o.ask(ctx, adv, c, system, user)
		},
	}, nil
}

// call is what one opinion call asks for.
type call struct {
	form    string
	choices []string
	mode    string
	note    string // why the mode differs from what the agent asked, if it does
}

const (
	independentRule = "The agent has not told you its own view: answer from the facts given, as if you were asked first."
	critiqueRule    = "The agent shares its draft. Review it: what is wrong, missing or risky, and what would you change. Say plainly if it is sound; do not rewrite it from scratch unless it is unsound."
)

// resolveMode picks the mode for one call: the operator's setting when it
// is fixed, else what the agent asked, else critique with a draft and
// independent without.
func (o *Opinion) resolveMode(asked string, hasDraft bool) (mode, note string, err error) {
	switch asked {
	case "", ModeIndependent, ModeCritique:
	default:
		return "", "", fmt.Errorf("mode must be independent or critique, not %q", asked)
	}
	o.mu.Lock()
	fixed := o.Mode
	o.mu.Unlock()
	switch fixed {
	case ModeIndependent:
		if hasDraft || asked == ModeCritique {
			note = "the operator set every opinion to independent: your draft was not shown"
		}
		return ModeIndependent, note, nil
	case ModeCritique:
		if !hasDraft {
			return "", "", errors.New("the operator set every opinion to critique: send your proposed answer or plan in draft")
		}
		if asked == ModeIndependent {
			note = "the operator set every opinion to critique: your draft was shown"
		}
		return ModeCritique, note, nil
	}
	if asked == "" {
		asked = ModeIndependent
		if hasDraft {
			asked = ModeCritique
		}
	}
	if asked == ModeCritique && !hasDraft {
		return "", "", errors.New("mode critique needs your proposed answer or plan in draft")
	}
	if asked == ModeIndependent && hasDraft {
		note = "mode independent: your draft was not shown"
	}
	return asked, note, nil
}

func preview(context_, draft string) string {
	if draft == "" {
		return context_
	}
	return context_ + "\n\n--- draft ---\n" + draft
}

// The score levels a decision model chooses between, lowest first.
var scoreLevels = []string{"1: very poor", "2: poor", "3: acceptable", "4: good", "5: very good"}

// noneOption is added to every choice for a decision model, which must
// otherwise pick one of the options even when none fits.
const noneOption = "none"

func (o *Opinion) prepareDecision(adv *Advisor, question, context_, draft string, c call) (*Action, error) {
	form, choices := c.form, c.choices
	q := ollama.SystemOneQuestion{Instructions: question}
	switch form {
	case "open":
		return nil, fmt.Errorf("%s is a decision model: it answers form yes_no, choice or score, not open questions; ask a chat advisor for those", adv.Name)
	case "yes_no":
		q.Type = "noul"
		q.Criteria = map[string]string{"true": "Yes", "false": "No"}
	case "choice":
		q.Type = "choice"
		crit := map[string]string{}
		for i, c := range choices {
			crit[fmt.Sprint(i+1)] = c
		}
		crit[noneOption] = "None of the listed options fits"
		q.Criteria = crit
	case "score":
		q.Type = "score"
		q.Criteria = scoreLevels
	}
	state := strings.TrimSpace(context_)
	if c.mode == ModeCritique {
		state = strings.TrimSpace(state + "\n\nThe agent's draft:\n" + draft)
	}
	if state == "" {
		state = question // the API needs a state; the question alone is all there is
	}
	if n := len(state) + len(question) + 512; n > ollama.SystemOneMaxText {
		return nil, fmt.Errorf("the context is too long for %s (about %d KiB; at most %d KiB of text): send only the part the decision needs", adv.Name, n>>10, ollama.SystemOneMaxText>>10)
	}
	req := ollama.SystemOneRequest{Model: adv.Model, State: state, Questions: map[string]ollama.SystemOneQuestion{"answer": q}, KeepAlive: adv.KeepAlive}
	return &Action{
		Summary: fmt.Sprintf("ask %s for a decision (%s, %s): %s", adv.Name, c.mode, form, oneLine(question, 120)),
		Preview: preview(context_, draft),
		Run: func(ctx context.Context) (string, error) {
			return o.decide(ctx, adv, c, req)
		},
	}, nil
}

func (o *Opinion) decide(ctx context.Context, adv *Advisor, c call, req ollama.SystemOneRequest) (string, error) {
	form, choices := c.form, c.choices
	timeout := adv.Timeout
	if timeout <= 0 {
		timeout = 300 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	start := time.Now()
	res, err := adv.Decider.SystemOne(ctx, req)
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return "", fmt.Errorf("%s did not answer within %s", adv.Name, timeout)
		}
		return "", fmt.Errorf("asking %s: %w", adv.Name, err)
	}
	a, ok := res.Answers["answer"]
	if !ok {
		return "", fmt.Errorf("%s returned no answer", adv.Name)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Decision from %s (%s on %s, %s; a decision model: it picks from the given answers, it does not reason in words):\n\n", adv.Name, adv.Model, adv.Where, c.mode)
	switch form {
	case "yes_no":
		verdict := "NO"
		if a.Noul >= 0.5 {
			verdict = "YES"
		}
		fmt.Fprintf(&b, "%s (probability of yes: %.2f)\n", verdict, a.Noul)
		if a.Noul > 0.35 && a.Noul < 0.65 {
			b.WriteString("[close to even: the advisor is undecided. Report it as undecided, not as a yes or a no, or ask a chat advisor]\n")
		}
	case "choice":
		label := func(key string) string {
			if key == noneOption {
				return "none of the options"
			}
			var i int
			if _, err := fmt.Sscan(key, &i); err == nil && i >= 1 && i <= len(choices) {
				return choices[i-1]
			}
			return key
		}
		fmt.Fprintf(&b, "%s (confidence %.2f)\n", label(a.Choice), a.Confidence)
		keys := make([]string, 0, len(a.Probabilities))
		for k := range a.Probabilities {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool { return a.Probabilities[keys[i]] > a.Probabilities[keys[j]] })
		for _, k := range keys {
			fmt.Fprintf(&b, "  %.2f  %s\n", a.Probabilities[k], label(k))
		}
	case "score":
		fmt.Fprintf(&b, "SCORE: %.1f of 5 (confidence %.2f)\n", a.Score+1, a.Confidence)
	}
	if c.note != "" {
		fmt.Fprintf(&b, "\n[%s]", c.note)
	}
	fmt.Fprintf(&b, "\n[a probability from another model, not a checked fact; confidence is how sure it is, not how likely it is right; %d input tokens, %.1fs]", res.Usage.InputTokens, time.Since(start).Seconds())
	return b.String(), nil
}

var thinkBlock = regexp.MustCompile(`(?s)<think>.*?</think>`)

func (o *Opinion) ask(ctx context.Context, adv *Advisor, c call, system, user string) (string, error) {
	form, choices := c.form, c.choices
	timeout := adv.Timeout
	if timeout <= 0 {
		timeout = 300 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	opts := map[string]any{}
	for k, v := range adv.Options {
		opts[k] = v
	}
	if adv.NumCtx > 0 {
		opts["num_ctx"] = adv.NumCtx
	}
	req := llm.ChatRequest{
		Model:     adv.Model,
		Messages:  []llm.Message{{Role: "system", Content: system}, {Role: "user", Content: user}},
		Stream:    true,
		Think:     adv.Think,
		Options:   opts,
		KeepAlive: adv.KeepAlive,
	}
	start := time.Now()
	res, err := adv.Backend.ChatStream(ctx, req, func(llm.Message) {})
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return "", fmt.Errorf("%s did not answer within %s", adv.Name, timeout)
		}
		return "", fmt.Errorf("asking %s: %w", adv.Name, err)
	}
	answer := strings.TrimSpace(thinkBlock.ReplaceAllString(res.Message.Content, ""))
	if answer == "" {
		return "", fmt.Errorf("%s gave an empty answer", adv.Name)
	}
	if o.MaxOutput > 0 && len(answer) > o.MaxOutput {
		answer = answer[:o.MaxOutput] + "\n[answer truncated]"
	}
	var b strings.Builder
	label := "independent"
	if c.mode == ModeCritique {
		label = "critique of your draft"
	}
	fmt.Fprintf(&b, "Second opinion from %s (%s on %s, %s):\n\n%s\n\n", adv.Name, adv.Model, adv.Where, label, answer)
	if note := formNote(form, choices, answer); note != "" {
		b.WriteString("[" + note + "]\n")
	}
	if c.note != "" {
		b.WriteString("[" + c.note + "]\n")
	}
	fmt.Fprintf(&b, "[advice from another model, to weigh rather than follow; %d tokens, %.1fs]", res.EvalCount, time.Since(start).Seconds())
	return b.String(), nil
}

// formNote says when an answer is not in the requested form, so the agent
// does not read a verdict into it.
func formNote(form string, choices []string, answer string) string {
	first := strings.TrimSpace(strings.SplitN(answer, "\n", 2)[0])
	first = strings.Trim(first, "*_#` .:")
	switch form {
	case "yes_no":
		u := strings.ToUpper(first)
		if !strings.HasPrefix(u, "YES") && !strings.HasPrefix(u, "NO") {
			return "the advisor did not start with YES or NO"
		}
	case "choice":
		for _, c := range choices {
			if strings.EqualFold(first, strings.TrimSpace(c)) || strings.HasPrefix(strings.ToLower(first), strings.ToLower(strings.TrimSpace(c))) {
				return ""
			}
		}
		return "the advisor's first line is not one of the options"
	case "score":
		if !regexp.MustCompile(`(?i)^SCORE:?\s*[1-5]\b`).MatchString(first) {
			return "the advisor did not give a SCORE from 1 to 5"
		}
	}
	return ""
}

func oneLine(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len([]rune(s)) > max {
		s = string([]rune(s)[:max]) + "…"
	}
	return s
}
