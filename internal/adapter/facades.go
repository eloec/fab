package adapter

import "context"

// QueueFacade is the contract every queue adapter satisfies.
//
// Mirrors the Python Protocol from elo_adapters.md §4: publish, subscribe,
// create_queue, delete_queue. The handler signature matches the doc exactly,
// allowing adapters to be implemented straightforwardly across providers.
type QueueFacade interface {
	Adapter
	Publish(ctx context.Context, queue string, message []byte, attributes map[string]string) (string, error)
	Subscribe(ctx context.Context, queue string, handler QueueHandler, opts SubscribeOptions) error
	CreateQueue(ctx context.Context, name string, config QueueConfig) error
	DeleteQueue(ctx context.Context, name string) error
}

// QueueConfig is the per-queue configuration passed to CreateQueue.
type QueueConfig struct {
	VisibilityTimeoutSeconds int
	MaxReceiveCount          int
	DeadLetterQueue          string
}

// QueueHandler processes one message. Returning an error causes the adapter
// to retry per its provider's semantics.
type QueueHandler func(ctx context.Context, message []byte, attributes map[string]string) error

// SubscribeOptions controls the consumer loop concurrency.
type SubscribeOptions struct {
	MaxConcurrent int
}

// StorageFacade is the contract for object/blob storage (s3 / gcs / minio).
type StorageFacade interface {
	Adapter
	Put(ctx context.Context, key string, body []byte, contentType string) (string, error)
	Get(ctx context.Context, key string) ([]byte, error)
	Delete(ctx context.Context, key string) error
	URL(ctx context.Context, key string, ttl int) (string, error)
}

// SecretsFacade is FC2 — the mandatory secrets contract.
//
// Every environment, including dev, must use a SecretsFacade. The local-vault
// adapter exists for development so the secret injection path is identical
// across environments (elo_philosophy.md §FC2).
type SecretsFacade interface {
	Adapter
	GetSecret(ctx context.Context, ref string) (string, error)
	SetSecret(ctx context.Context, ref, value string) error
}

// AIFacade is the contract for the AI adapter (anthropic / openai / bedrock /
// ollama / local). Implementations expose a single Generate that returns
// model output.
type AIFacade interface {
	Adapter
	Generate(ctx context.Context, prompt string, opts AIOptions) (string, error)
}

// AIOptions controls per-call model parameters. Empty fields fall back to the
// adapter's defaults from foundry.yaml.
type AIOptions struct {
	Model       string
	MaxTokens   int
	Temperature float64
	System      string
}
