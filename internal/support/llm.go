package support

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"
)

// Model is one AI model. Any provider can sit behind this.
type Model interface {
	Name() string
	// Chat sends the conversation so far and returns the model's next turn.
	Chat(ctx context.Context, system string, turns []Turn, step Step) (Turn, error)
}

// Step says what the model may do next.
type Step int

const (
	MustUseTools Step = iota // the first turn: facts first, no answer yet
	MayAnswer
)

// Turn is one message: a question, the model's reply, or the results of its tool calls.
type Turn struct {
	Text    string
	Calls   []Call
	Results []Result
	// Raw is the model's reply exactly as received. Gemini wants it back unchanged.
	Raw json.RawMessage
}

type Call struct{ ID, Name string }

type Result struct {
	Call
	Data map[string]any
}

// errLimit means that the model's quota is used up.
type errLimit struct{ wait time.Duration }

func (e errLimit) Error() string { return "rate limit reached, free again in " + e.wait.String() }

var errNoModel = errors.New("no model available")

const (
	perCall = 5 * time.Second
	// A model that failed is skipped for this long, so that not every customer waits
	// for the same broken model.
	restAfterFailure = 5 * time.Minute
)

// Chain is a list of models, best first. If one has reached its limit, is overloaded
// or too slow, the next one takes over by itself.
type Chain struct {
	models []Model
	now    func() time.Time

	mu      sync.Mutex
	resting map[string]time.Time // model → when to try it again
}

func NewChain(models ...Model) *Chain {
	return &Chain{models: models, now: time.Now, resting: map[string]time.Time{}}
}

// Try runs fn with each available model until one succeeds. An errRejected answer ends
// it: asking more models costs time, and the template is always correct.
func (c *Chain) Try(ctx context.Context, fn func(Model) error) (name string, err error) {
	err = errNoModel
	for _, m := range c.models {
		if ctx.Err() != nil {
			break
		}
		if c.isResting(m.Name()) {
			continue
		}
		if err = fn(m); err == nil || errors.Is(err, errRejected) {
			return m.Name(), err
		}
		wait := restAfterFailure
		var limit errLimit
		if errors.As(err, &limit) {
			wait = limit.wait
		}
		c.rest(m.Name(), wait)
		slog.WarnContext(ctx, "ai model failed, trying the next one", "model", m.Name(), "skip_for", wait.String(), "err", err)
	}
	return "", err
}

func (c *Chain) isResting(name string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now().Before(c.resting[name])
}

func (c *Chain) rest(name string, d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.resting[name] = c.now().Add(d)
}
