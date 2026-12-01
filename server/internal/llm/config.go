// Package llm is the shared OpenAI-compatible layer for AI features: one
// structured-output call with a strict JSON Schema, independent server-side
// validation, exactly one retry for malformed output, classified errors, and
// a metadata-only call log. Keys, prompts, inputs and outputs are never logged.
package llm

import (
	"net/url"
	"strconv"
	"strings"
	"time"
)

// DefaultBaseURL is used when LLM_BASE_URL is unset or empty.
const DefaultBaseURL = "https://api.openai.com/v1"

// Environment variable names. Only these names (never values) appear in status.
const (
	EnvEnabled    = "LLM_ENABLED"
	EnvBaseURL    = "LLM_BASE_URL"
	EnvAPIKey     = "LLM_API_KEY"
	EnvModelFast  = "LLM_MODEL_FAST"
	EnvModelBatch = "LLM_MODEL_BATCH"
)

// Profile picks the model: fast for calls a person waits on, batch for
// background work.
type Profile string

const (
	Fast  Profile = "fast"
	Batch Profile = "batch"
)

// Config comes from the environment only. Requests never carry URLs or keys.
type Config struct {
	Enabled    bool
	BaseURL    string
	APIKey     string
	ModelFast  string
	ModelBatch string
	// Per-attempt deadlines. Zero means the defaults below.
	FastTimeout  time.Duration
	BatchTimeout time.Duration
}

const (
	defaultFastTimeout  = 30 * time.Second
	defaultBatchTimeout = 120 * time.Second
)

// ConfigFromEnv reads the LLM_* variables. Empty values count as unset
// (compose passes empty strings for variables that are not set).
func ConfigFromEnv(getenv func(string) string) Config {
	enabled, _ := strconv.ParseBool(strings.TrimSpace(getenv(EnvEnabled)))
	return Config{
		Enabled:    enabled,
		BaseURL:    strings.TrimSpace(getenv(EnvBaseURL)),
		APIKey:     strings.TrimSpace(getenv(EnvAPIKey)),
		ModelFast:  strings.TrimSpace(getenv(EnvModelFast)),
		ModelBatch: strings.TrimSpace(getenv(EnvModelBatch)),
	}
}

func (c Config) baseURL() string {
	if c.BaseURL == "" {
		return DefaultBaseURL
	}
	return c.BaseURL
}

// validBaseURL accepts an absolute http(s) URL without credentials, query or fragment.
func validBaseURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	return (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" && u.User == nil && u.RawQuery == "" && u.Fragment == ""
}

func (c Config) model(p Profile) string {
	if p == Batch {
		return c.ModelBatch
	}
	return c.ModelFast
}

func (c Config) timeout(p Profile) time.Duration {
	if p == Batch {
		if c.BatchTimeout > 0 {
			return c.BatchTimeout
		}
		return defaultBatchTimeout
	}
	if c.FastTimeout > 0 {
		return c.FastTimeout
	}
	return defaultFastTimeout
}

// Status is the secret-free view of the configuration.
type Status struct {
	Enabled    bool     `json:"enabled"`
	Configured bool     `json:"configured"`
	Missing    []string `json:"missing"`
	ModelFast  string   `json:"modelFast"`
	ModelBatch string   `json:"modelBatch"`
}

// Status reports what is missing without exposing the key or the base URL.
func (c Config) Status() Status {
	missing := []string{}
	if !validBaseURL(c.baseURL()) {
		missing = append(missing, EnvBaseURL)
	}
	if c.APIKey == "" {
		missing = append(missing, EnvAPIKey)
	}
	if c.ModelFast == "" {
		missing = append(missing, EnvModelFast)
	}
	if c.ModelBatch == "" {
		missing = append(missing, EnvModelBatch)
	}
	return Status{Enabled: c.Enabled, Configured: len(missing) == 0, Missing: missing, ModelFast: c.ModelFast, ModelBatch: c.ModelBatch}
}
