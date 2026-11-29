package ollama

import "context"

// System One is Ollama's API for decision models such as Kev
// (POST /v1/systemone, Ollama 0.35 or later; Kev needs 0.40.4): the model
// does not write text, it answers bounded questions about a state with
// probabilities. One JSON response, no streaming and no sampling options.

// SystemOneMaxText is the most text (state and questions) a local request
// may carry.
const SystemOneMaxText = 64 << 10

type SystemOneRequest struct {
	Model     string                       `json:"model"`
	State     string                       `json:"state"`
	Questions map[string]SystemOneQuestion `json:"questions"`
	KeepAlive string                       `json:"keep_alive,omitempty"`
}

// SystemOneQuestion is one question. Criteria is, by type:
//
//	noul:   map[string]string{"true": ..., "false": ...} (optional)
//	choice: map[string]string, option key to description (2 or more)
//	score:  []string, levels from the lowest (index 0) to the highest
type SystemOneQuestion struct {
	Type         string `json:"type"` // noul | choice | score
	Instructions string `json:"instructions"`
	Criteria     any    `json:"criteria,omitempty"`
}

type SystemOneAnswer struct {
	Type          string             `json:"type"`
	Noul          float64            `json:"noul,omitempty"`   // noul: the probability of true
	Choice        string             `json:"choice,omitempty"` // choice: the most likely key
	Score         float64            `json:"score,omitempty"`  // score: the probability-weighted average of the zero-based levels
	Legend        map[string]string  `json:"legend,omitempty"`
	Probabilities map[string]float64 `json:"probabilities,omitempty"`
	Confidence    float64            `json:"confidence,omitempty"` // how concentrated the answer is, not how likely it is right
}

type SystemOneResponse struct {
	Model   string                     `json:"model"`
	Answers map[string]SystemOneAnswer `json:"answers"`
	Usage   struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
}

// SystemOne asks a decision model.
func (c *Client) SystemOne(ctx context.Context, req SystemOneRequest) (*SystemOneResponse, error) {
	var out SystemOneResponse
	if err := c.postJSON(ctx, "/v1/systemone", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
