package support

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/YashSejani/realtime-dispatch/internal/delay"
	"github.com/YashSejani/realtime-dispatch/internal/orders"
)

// readyFacts: food ready, no rider yet, 17 minutes to go.
func readyFacts() facts {
	eta := int64(17 * 60)
	return facts{orderID: uuid.New(), status: orders.Ready, payment: orders.Paid, etaSeconds: &eta, reason: delay.NoRiderAvailable}
}

func minutes(n int) *int { return &n }

func TestCheckCatchesWrongAnswers(t *testing.T) {
	good := final{Answer: "Your food is ready and we're looking for a rider. It should arrive in about 17 minutes.", Status: "READY", ETAMinutes: minutes(17)}
	all := []string{statusTool, "get_eta"}
	for _, c := range []struct {
		name   string
		change func(*final, *facts)
		ok     bool
	}{
		{"correct", func(*final, *facts) {}, true},
		{"two minutes off is fine", func(a *final, _ *facts) { a.Answer, a.ETAMinutes = "It's ready. About 19 minutes.", minutes(19) }, true},
		{"will be delivered soon", func(a *final, _ *facts) { a.Answer = "It's ready and will be delivered in 17 minutes." }, true},
		{"wrong status", func(a *final, _ *facts) { a.Status = "PICKED_UP" }, false},
		{"wrong status only in the text", func(a *final, _ *facts) { a.Answer = "Your order has been delivered!" }, false},
		{"status name in the text", func(a *final, _ *facts) { a.Answer = "It is now PICKED_UP." }, false},
		{"cancelled", func(a *final, _ *facts) { a.Answer = "Sorry, it was cancelled." }, false},
		{"on its way", func(a *final, _ *facts) { a.Answer = "It's on its way to you." }, false},
		{"rider that doesn't exist", func(a *final, _ *facts) { a.Answer = "Your rider is nearly there." }, false},
		{"rider that does", func(a *final, f *facts) { a.Answer, f.hasRider = "Your rider is going to the restaurant.", true }, true},
		{"wrong minutes in the field", func(a *final, _ *facts) { a.ETAMinutes = minutes(5) }, false},
		{"wrong minutes only in the text", func(a *final, _ *facts) { a.Answer = "It's ready. Just 5 more minutes!" }, false},
		{"range that is too wide", func(a *final, _ *facts) { a.Answer = "It's ready. 17-30 minutes." }, false},
		{"minutes in words", func(a *final, _ *facts) { a.Answer = "It's ready. Only five minutes!" }, false},
		{"hours", func(a *final, _ *facts) { a.Answer = "It's ready. It takes 17 hours." }, false},
		{"clock time", func(a *final, _ *facts) { a.Answer = "It's ready. Expect it at 17:17." }, false},
		{"minutes without an eta", func(a *final, f *facts) { f.etaSeconds = nil }, false},
		{"refund promise", func(a *final, _ *facts) { a.Answer = "We'll refund you." }, false},
		{"another script", func(a *final, _ *facts) { a.Answer = "आपका ऑर्डर पहुँच गया है" }, false},
		{"other digits", func(a *final, _ *facts) { a.Answer = "It's ready. ५ minutes." }, false},
		{"accents and emoji are fine", func(a *final, _ *facts) { a.Answer = "Your soufflé is ready 🎉 It'll take about 17 minutes." }, true},
		{"empty", func(a *final, _ *facts) { a.Answer = " " }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, f := good, readyFacts()
			c.change(&a, &f)
			err := check(a, f, all)
			if (err == nil) != c.ok || (err != nil && !errors.Is(err, errRejected)) {
				t.Errorf("%q: %v", a.Answer, err)
			}
		})
	}
	if check(good, readyFacts(), []string{"get_eta"}) == nil {
		t.Error("an answer without looking up the status was accepted")
	}
}

// The template must pass the same check as the AI, in every situation.
func TestTemplateIsAlwaysCorrect(t *testing.T) {
	for _, status := range orders.AllStatuses() {
		for reason := range whyLate {
			for _, rider := range []bool{false, true} {
				for _, payment := range []string{orders.Unpaid, orders.Paid, orders.RefundPending} {
					f := readyFacts()
					f.status, f.reason, f.payment = status, reason, payment
					// A rider exists exactly from the accept on.
					f.hasRider = rider || status == orders.PickedUp || status == orders.Delivered ||
						reason == delay.RiderOffline || reason == delay.RiderDelayedToPickup || reason == delay.SlowRoute
					text := template(f)
					if err := check(final{Answer: text, Status: string(status), ETAMinutes: minutes(17)}, f, []string{statusTool}); err != nil {
						t.Errorf("%s %s: %q: %v", status, reason, text, err)
					}
				}
			}
		}
	}
}

// fake plays back a script of replies.
type fake struct {
	name   string
	script []Turn
	err    error
	calls  int
	saw    [][]Turn
}

func (f *fake) Name() string { return f.name }
func (f *fake) Chat(_ context.Context, _ string, turns []Turn, step Step) (Turn, error) {
	f.calls++
	f.saw = append(f.saw, turns)
	if f.err != nil {
		return Turn{}, f.err
	}
	n := 0 // how many times the model has spoken in this conversation
	for _, t := range turns {
		if t.Calls != nil {
			n++
		}
	}
	return f.script[min(n, len(f.script)-1)], nil
}

func callTools(names ...string) Turn {
	var t Turn
	for _, n := range names {
		t.Calls = append(t.Calls, Call{Name: n})
	}
	return t
}

func says(answer, status string, eta *int) Turn {
	b, _ := json.Marshal(final{answer, status, eta})
	return Turn{Text: string(b)}
}

func honest(name string) *fake {
	return &fake{name: name, script: []Turn{callTools(statusTool, "get_eta"), says("Your food is ready. About 17 minutes.", "READY", minutes(17))}}
}

func ask(models ...Model) response {
	return NewService(nil, nil, NewChain(models...)).answer(context.Background(), "where is my order?", readyFacts())
}

func TestHonestModelAnswers(t *testing.T) {
	m := honest("a")
	r := ask(m)
	if r.Source != "llm" || r.Model != "a" || len(r.ToolCalls) != 2 || r.ToolCalls[0].Result["status"] != orders.Ready {
		t.Errorf("%+v", r)
	}
	if last := m.saw[1]; len(last) != 3 || last[2].Results[1].Data["eta_minutes"] == nil {
		t.Errorf("the model didn't get the tool results: %+v", last)
	}
}

func TestWrongModelsAreReplacedByTheTemplate(t *testing.T) {
	for name, script := range map[string][]Turn{
		"claims the wrong status": {callTools(statusTool), says("It has been delivered.", "DELIVERED", nil)},
		"never looks it up":       {callTools("get_eta"), says("It's ready.", "READY", nil)},
		"doesn't use tools":       {says("It's ready.", "READY", nil)},
		"invents a tool":          {callTools("cancel_order"), says("It's ready.", "READY", nil)},
		"doesn't send JSON":       {callTools(statusTool), {Text: "It's ready."}},
		"never stops":             {callTools(statusTool)},
	} {
		t.Run(name, func(t *testing.T) {
			m := &fake{name: "liar", script: script}
			r := ask(m)
			if r.Source != "template" || r.Model != "" || r.Answer != template(readyFacts()) {
				t.Errorf("%+v", r)
			}
		})
	}
}

func TestNextModelTakesOver(t *testing.T) {
	limited := &fake{name: "best", err: errLimit{wait: 45 * time.Second}}
	broken := &fake{name: "second", err: errors.New("HTTP 503")}
	works := honest("third")
	chain := NewChain(limited, broken, works)
	now := time.Now()
	chain.now = func() time.Time { return now }
	s := NewService(nil, nil, chain)
	question := func() string { return s.answer(context.Background(), "?", readyFacts()).Model }

	if got := question(); got != "third" {
		t.Fatalf("answered by %q", got)
	}
	question()
	if limited.calls != 1 || broken.calls != 1 {
		t.Errorf("resting models were asked again: %d and %d calls", limited.calls, broken.calls)
	}
	// The limit is over: back to the best model.
	limited.err, limited.script = nil, works.script
	now = now.Add(46 * time.Second)
	if got := question(); got != "best" {
		t.Errorf("answered by %q after the limit was over", got)
	}
}

func TestNoModelLeft(t *testing.T) {
	if r := ask(&fake{name: "a", err: errLimit{wait: time.Hour}}); r.Source != "template" || r.Answer == "" {
		t.Errorf("%+v", r)
	}
	if r := ask(); r.Source != "template" || !r.Grounded {
		t.Errorf("without a key: %+v", r)
	}
}

func TestGeminiProtocol(t *testing.T) {
	var got []map[string]any
	replies := []string{
		`{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"get_order_status","args":{},"id":"c1"},"thoughtSignature":"keep-me"}]}}]}`,
		`{"candidates":[{"content":{"role":"model","parts":[{"text":"thinking","thought":true},{"text":"{\"answer\":\"It's ready.\",\"status_mentioned\":\"READY\"}"}]}}]}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-goog-api-key") != "k" || r.URL.RawQuery != "" || !strings.HasSuffix(r.URL.Path, "/some-model:generateContent") {
			t.Errorf("wrong request %s", r.URL)
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		got = append(got, body)
		_, _ = w.Write([]byte(replies[len(got)-1]))
	}))
	defer srv.Close()
	g := NewGemini("some-model", "k")
	g.baseURL = srv.URL + "/"
	if r := ask(g); r.Source != "llm" || r.Answer != "It's ready." {
		t.Fatalf("%+v", r)
	}
	// Google refuses both settings in one request.
	first, second := got[0], got[1]
	if first["toolConfig"] == nil || first["generationConfig"].(map[string]any)["responseMimeType"] != nil {
		t.Error("the first request must only force tools")
	}
	if second["toolConfig"] != nil || second["generationConfig"].(map[string]any)["responseMimeType"] != "application/json" {
		t.Error("the second request must only ask for JSON")
	}
	if b, _ := json.Marshal(second["contents"]); !strings.Contains(string(b), "keep-me") || !strings.Contains(string(b), `"id":"c1"`) {
		t.Errorf("the model's own turn must go back unchanged: %s", b)
	}
}

func TestLimitWait(t *testing.T) {
	// Shortened from a real reply.
	reply := func(quota string) []byte {
		return []byte(`{"error":{"code":429,"details":[{"@type":"type.googleapis.com/google.rpc.Help"},
			{"@type":"type.googleapis.com/google.rpc.QuotaFailure","violations":[{"quotaId":"` + quota + `"}]},
			{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"44s"}]}}`)
	}
	if w := limitWait(reply("GenerateRequestsPerMinutePerProjectPerModel-FreeTier")); w != 45*time.Second {
		t.Errorf("per minute: %v", w)
	}
	if w := limitWait(reply("GenerateRequestsPerDayPerProjectPerModel-FreeTier")); w != time.Hour {
		t.Errorf("per day: %v", w)
	}
	if w := limitWait([]byte("not json")); w != time.Minute {
		t.Errorf("unreadable: %v", w)
	}
}
