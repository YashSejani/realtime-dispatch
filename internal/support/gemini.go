package support

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const geminiURL = "https://generativelanguage.googleapis.com/v1beta/models/"

// Gemini calls Google's generateContent endpoint.
type Gemini struct {
	model, key, baseURL string
	http                *http.Client
}

func NewGemini(model, key string) *Gemini {
	return &Gemini{model: model, key: key, baseURL: geminiURL, http: &http.Client{}}
}

func (g *Gemini) Name() string { return g.model }

type object = map[string]any

func (g *Gemini) Chat(ctx context.Context, system string, turns []Turn, step Step) (Turn, error) {
	ctx, cancel := context.WithTimeout(ctx, perCall)
	defer cancel()

	contents := make([]any, len(turns))
	for i, t := range turns {
		switch {
		case t.Raw != nil:
			contents[i] = t.Raw
		case t.Results != nil:
			parts := make([]any, len(t.Results))
			for j, r := range t.Results {
				answer := object{"name": r.Name, "response": r.Data}
				if r.ID != "" {
					answer["id"] = r.ID
				}
				parts[j] = object{"functionResponse": answer}
			}
			contents[i] = object{"role": "user", "parts": parts}
		default:
			contents[i] = object{"role": "user", "parts": []any{object{"text": t.Text}}}
		}
	}
	declarations := make([]any, len(tools))
	for i, t := range tools {
		declarations[i] = object{"name": t.name, "description": t.description}
	}
	config := object{"temperature": 0, "maxOutputTokens": 1024, "thinkingConfig": object{"thinkingLevel": "low"}}
	body := object{
		"systemInstruction": object{"parts": []any{object{"text": system}}},
		"contents":          contents,
		"tools":             []any{object{"functionDeclarations": declarations}},
		"generationConfig":  config,
	}
	// Gemini refuses "must call a tool" and "answer in JSON" in one request.
	if step == MustUseTools {
		body["toolConfig"] = object{"functionCallingConfig": object{"mode": "ANY"}}
	} else {
		config["responseMimeType"], config["responseSchema"] = "application/json", answerSchema
	}
	return g.send(ctx, body)
}

var answerSchema = object{
	"type": "OBJECT",
	"properties": object{
		"answer":                object{"type": "STRING"},
		"status_mentioned":      object{"type": "STRING"},
		"eta_minutes_mentioned": object{"type": "INTEGER", "nullable": true},
	},
	"required": []string{"answer", "status_mentioned"},
}

func (g *Gemini) send(ctx context.Context, body object) (Turn, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return Turn{}, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", g.baseURL+g.model+":generateContent", bytes.NewReader(raw))
	if err != nil {
		return Turn{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-goog-api-key", g.key) // in a header, because addresses get logged
	res, err := g.http.Do(req)
	if err != nil {
		return Turn{}, err
	}
	defer res.Body.Close()
	reply, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return Turn{}, err
	}
	if res.StatusCode == http.StatusTooManyRequests {
		return Turn{}, errLimit{wait: limitWait(reply)}
	}
	if res.StatusCode != http.StatusOK {
		return Turn{}, fmt.Errorf("gemini answered HTTP %d", res.StatusCode)
	}
	return parseTurn(reply)
}

func parseTurn(reply []byte) (Turn, error) {
	var out struct {
		Candidates []struct {
			Content json.RawMessage `json:"content"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal(reply, &out); err != nil || len(out.Candidates) == 0 {
		return Turn{}, errors.New("gemini sent no answer")
	}
	var content struct {
		Parts []struct {
			Text         string `json:"text"`
			Thought      bool   `json:"thought"`
			FunctionCall *struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"functionCall"`
		} `json:"parts"`
	}
	turn := Turn{Raw: out.Candidates[0].Content}
	if err := json.Unmarshal(turn.Raw, &content); err != nil {
		return Turn{}, errors.New("gemini sent an unreadable answer")
	}
	for _, p := range content.Parts {
		if p.FunctionCall != nil {
			turn.Calls = append(turn.Calls, Call{ID: p.FunctionCall.ID, Name: p.FunctionCall.Name})
		} else if !p.Thought {
			turn.Text += p.Text
		}
	}
	if turn.Text == "" && len(turn.Calls) == 0 {
		return Turn{}, errors.New("gemini sent an empty answer") // it happens; the next model takes over
	}
	return turn, nil
}

// limitWait reads from the 429 reply how long to leave the model alone.
func limitWait(reply []byte) time.Duration {
	var e struct {
		Error struct {
			Details []struct {
				RetryDelay string `json:"retryDelay"`
				Violations []struct {
					QuotaID string `json:"quotaId"`
				} `json:"violations"`
			} `json:"details"`
		} `json:"error"`
	}
	wait := time.Minute
	if json.Unmarshal(reply, &e) != nil {
		return wait
	}
	for _, d := range e.Error.Details {
		if v, err := time.ParseDuration(d.RetryDelay); err == nil && v > 0 {
			wait = v + time.Second
		}
	}
	for _, d := range e.Error.Details {
		for _, v := range d.Violations {
			if strings.Contains(v.QuotaID, "PerDay") {
				return max(wait, time.Hour) // look again every hour; the day resets in between
			}
		}
	}
	return wait
}
