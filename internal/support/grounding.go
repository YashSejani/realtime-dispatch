package support

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/YashSejani/realtime-dispatch/internal/orders"
)

// errRejected means that the model's answer doesn't match the facts.
var errRejected = errors.New("answer rejected")

// final is what the model must answer with. It has to name the status and the time it
// talks about separately, which makes them easy to check.
type final struct {
	Answer     string `json:"answer"`
	Status     string `json:"status_mentioned"`
	ETAMinutes *int   `json:"eta_minutes_mentioned"`
}

const etaToleranceMinutes = 2

// claims are phrases that state a status as a fact. "It will be delivered soon" is fine
// for an order on its way, so only finished forms count.
var claims = []struct {
	pattern *regexp.Regexp
	allowed []orders.Status
}{
	{regexp.MustCompile(`\b(has|have|was|is|been)( already| just| now)?( been)? delivered\b`), []orders.Status{orders.Delivered}},
	{regexp.MustCompile(`\b(has|have|was|is|been)( already| just| now)?( been)? cancell?ed\b`), []orders.Status{orders.Cancelled}},
	{regexp.MustCompile(`\b(has|have|was|is|been)( already| just| now)?( been)? picked( it)? up\b|\bout for delivery\b|\bon (its|the|their|his|her) way to you\b`), []orders.Status{orders.PickedUp}},
}

var (
	numberPattern = regexp.MustCompile(`\d+`)
	// Times we can't compare with the ETA: other units, clock times and words.
	otherTime = regexp.MustCompile(`\b\d+\s*(hours?|hrs?|seconds?|secs?)\b|\d:\d{2}|\b\d+\s*(am|pm)\b|` +
		`\b(few|couple of|half|an|one|two|three|four|five|six|seven|eight|nine|ten|eleven|twelve|fifteen|twenty|thirty|forty|sixty)[ -](an )?(more )?(five[ -])?(minutes?|hours?)\b`)
	// The check only understands English, so an answer in another script is refused.
	otherScript   = regexp.MustCompile(`[^\p{Latin}\P{L}]|[^0-9\P{Nd}]`)
	riderPattern  = regexp.MustCompile(`\b(your|the|a) rider (is|has|was)\b`)
	refundPattern = regexp.MustCompile(`\brefund`)
)

// check compares every claim in the answer with the facts. If in doubt it says no: a
// plain correct answer is better than a nice wrong one.
func check(a final, f facts, called []string) error {
	reject := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", errRejected, fmt.Sprintf(format, args...))
	}
	if !slices.Contains(called, statusTool) {
		return reject("it never looked up the status")
	}
	if strings.TrimSpace(a.Answer) == "" || len(a.Answer) > 1000 {
		return reject("it is empty or too long")
	}
	if a.Status != string(f.status) {
		return reject("it says %q but the order is %s", a.Status, f.status)
	}
	if otherScript.MatchString(a.Answer) {
		return reject("it is not in English")
	}
	text := strings.ToLower(a.Answer)
	for _, s := range orders.AllStatuses() {
		// Only the exact names in capitals; "ready" and "delivered" are normal words.
		if s != f.status && regexp.MustCompile(`\b`+string(s)+`\b`).MatchString(a.Answer) {
			return reject("it mentions the status %s", s)
		}
	}
	for _, c := range claims {
		if c.pattern.MatchString(text) && !slices.Contains(c.allowed, f.status) {
			return reject("it claims %q", c.pattern.FindString(text))
		}
	}
	if !f.hasRider && riderPattern.MatchString(text) {
		return reject("it talks about a rider, but there is none")
	}
	if f.payment != orders.RefundPending && refundPattern.MatchString(text) {
		return reject("it talks about a refund that nobody promised")
	}
	return checkTimes(a, text, f, reject)
}

func checkTimes(a final, text string, f facts, reject func(string, ...any) error) error {
	real := f.etaMinutes()
	close := func(m int) bool {
		return real != nil && m >= *real-etaToleranceMinutes && m <= *real+etaToleranceMinutes
	}
	if a.ETAMinutes != nil && !close(*a.ETAMinutes) {
		return reject("it says %d minutes", *a.ETAMinutes)
	}
	// Every number must be the arrival time: there is nothing else worth counting.
	for _, number := range numberPattern.FindAllString(text, -1) {
		if m, err := strconv.Atoi(number); err != nil || !close(m) {
			return reject("it contains the number %s", number)
		}
	}
	if t := otherTime.FindString(text); t != "" {
		return reject("it mentions a time we can't check: %q", t)
	}
	return nil
}
