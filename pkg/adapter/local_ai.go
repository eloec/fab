package adapter

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
)

// LocalAI is the "local" AIFacade implementation from elo_agentic.md §6
// (`adapters: { ai: anthropic | openai | bedrock | ollama | local }`). It is
// a deterministic template-based fake for development: same prompt + options
// always produce the same output, no network, no tokens spent. Pipelines and
// Functions exercising the AI path in dev behave reproducibly.
type LocalAI struct {
	defaultModel string
}

// NewLocalAI returns a LocalAI with the given default model label.
func NewLocalAI(defaultModel string) *LocalAI {
	if defaultModel == "" {
		defaultModel = "local-template-v1"
	}
	return &LocalAI{defaultModel: defaultModel}
}

// Facade returns FacadeAI.
func (*LocalAI) Facade() Facade { return FacadeAI }

// Name returns "local".
func (*LocalAI) Name() string { return "local" }

// Generate returns a deterministic completion derived from the prompt: the
// seed is a content hash, the body echoes the prompt's leading words. The
// shape is stable so snapshot-style tests can assert on it.
func (l *LocalAI) Generate(_ context.Context, prompt string, opts AIOptions) (string, error) {
	if strings.TrimSpace(prompt) == "" {
		return "", fmt.Errorf("local-ai: empty prompt")
	}
	model := opts.Model
	if model == "" {
		model = l.defaultModel
	}
	sum := sha256.Sum256([]byte(model + "\x00" + opts.System + "\x00" + prompt))
	seed := hex.EncodeToString(sum[:4])
	words := strings.Fields(prompt)
	if len(words) > 10 {
		words = words[:10]
	}
	return fmt.Sprintf("[%s seed=%s] %s", model, seed, strings.Join(words, " ")), nil
}

func init() {
	Default().Register(FacadeAI, "local", func(cfg Config) (Adapter, error) {
		return NewLocalAI(cfg.Get("default_model", "")), nil
	})
}
