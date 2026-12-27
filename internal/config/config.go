// Package config reads all settings from the environment and fails fast on boot
// if something required is missing.
package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
)

type Config struct {
	DatabaseURL   string
	RedisURL      string
	Port          string
	JWTSecret     string
	WebhookSecret string
	AdminEmail    string
	AdminPassword string
	EvalEnabled   bool
	// DispatchWorkers is how many orders are matched with riders at the same time.
	DispatchWorkers int
	RateLimit       bool
	// LLMKey is empty when AI is off; support then answers with templates.
	LLMKey string
	// LLMModels are tried in this order, see support.Chain.
	LLMModels []string
}

// defaultModels were measured on Gemini's free tier on 27 Dec 2026: the best ones that
// answer within seconds first. The last two are stronger but were overloaded.
var defaultModels = []string{"gemini-3-flash-preview", "gemini-3.5-flash-lite", "gemini-3.1-flash-lite", "gemini-3.6-flash", "gemini-3.8-flash"}

func Load() (Config, error) {
	c := Config{
		DatabaseURL:   os.Getenv("DATABASE_URL"),
		RedisURL:      os.Getenv("REDIS_URL"),
		Port:          os.Getenv("PORT"),
		JWTSecret:     os.Getenv("JWT_SECRET"),
		WebhookSecret: os.Getenv("WEBHOOK_SECRET"),
		AdminEmail:    strings.ToLower(strings.TrimSpace(os.Getenv("ADMIN_EMAIL"))),
		AdminPassword: os.Getenv("ADMIN_PASSWORD"),
	}
	if c.Port == "" {
		c.Port = "8080"
	}

	// Collect every problem so one failed boot shows all of them.
	var errs []error
	if c.DatabaseURL == "" {
		errs = append(errs, errors.New("DATABASE_URL is required"))
	}
	if c.RedisURL == "" {
		errs = append(errs, errors.New("REDIS_URL is required"))
	}
	if len(c.JWTSecret) < 32 {
		errs = append(errs, errors.New("JWT_SECRET must be at least 32 characters"))
	}
	if c.WebhookSecret == "" {
		// An empty secret would let anyone sign a payment.
		errs = append(errs, errors.New("WEBHOOK_SECRET is required"))
	}
	if (c.AdminEmail == "") != (c.AdminPassword == "") {
		errs = append(errs, errors.New("set both ADMIN_EMAIL and ADMIN_PASSWORD, or neither"))
	}
	if v := os.Getenv("EVAL_ENABLED"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			errs = append(errs, fmt.Errorf("EVAL_ENABLED must be true or false, got %q", v))
		}
		c.EvalEnabled = b
	}
	if key := strings.TrimSpace(os.Getenv("LLM_API_KEY")); key != "replace_me" {
		c.LLMKey = key
	}
	for m := range strings.SplitSeq(os.Getenv("LLM_MODEL"), ",") {
		if m = strings.TrimSpace(m); m != "" {
			c.LLMModels = append(c.LLMModels, m)
		}
	}
	if len(c.LLMModels) == 0 {
		c.LLMModels = defaultModels
	}
	if p := os.Getenv("LLM_PROVIDER"); p != "" && p != "gemini" {
		errs = append(errs, fmt.Errorf("LLM_PROVIDER must be gemini, got %q", p))
	}
	c.RateLimit = true
	if v := os.Getenv("RATE_LIMIT_ENABLED"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			errs = append(errs, fmt.Errorf("RATE_LIMIT_ENABLED must be true or false, got %q", v))
		}
		c.RateLimit = b
	}
	c.DispatchWorkers = 8
	if v := os.Getenv("DISPATCH_WORKERS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 32 {
			errs = append(errs, fmt.Errorf("DISPATCH_WORKERS must be a number from 1 to 32, got %q", v))
		}
		c.DispatchWorkers = n
	}
	return c, errors.Join(errs...)
}
