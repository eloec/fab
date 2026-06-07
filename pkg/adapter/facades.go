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

// AuthFacade is the contract for identity providers (cognito / auth0 / okta).
// Apps don't construct it directly — `meta-auth` declares the facade in its
// layer.yaml, the foundry picks an implementation via `adapters: { auth: X }`,
// and apps consume it through the OSDK at session-establishment points.
type AuthFacade interface {
	Adapter
	// VerifyToken validates a bearer credential and returns the resolved
	// identity. A nil error guarantees the token is non-expired and signed by
	// a trusted issuer.
	VerifyToken(ctx context.Context, token string) (*AuthIdentity, error)
	// IssueToken mints a credential for a known user. Used by tests and by
	// internal-flow exchanges; production paths typically delegate to the
	// provider's hosted UI.
	IssueToken(ctx context.Context, userID string, ttlSeconds int) (string, error)
}

// AuthIdentity is the verified principal returned by AuthFacade.VerifyToken.
// It is shaped to compose with the meta-core User schema — UserID is the
// primary key in meta-core.User; OrganizationID matches User.organization_id.
type AuthIdentity struct {
	UserID         string
	OrganizationID string
	Email          string
	Roles          []string
	Provider       string
	Claims         map[string]string
}

// DatabaseFacade is the contract for relational data stores (postgres / rds /
// aurora / supabase). The interface is intentionally narrow — apps don't
// hand-craft SQL through this; they go through the OSDK, which compiles
// queries against the snapshot. The facade only exposes raw escape hatches
// (Exec/Query) for migrations, observability probes, and adapter-specific
// fallbacks (elo_philosophy.md §A9).
type DatabaseFacade interface {
	Adapter
	// DSN returns the resolved connection string. Used by `fab task migrate`
	// and by health checks. Carries no state — calling it is cheap.
	DSN() string
	// Ping verifies the connection is reachable. Returns nil on success.
	Ping(ctx context.Context) error
	// Exec runs a statement that returns no rows. The driver- and
	// provider-specific argument forms are abstracted by ?-style placeholders.
	Exec(ctx context.Context, sql string, args ...any) error
	// Query runs a SELECT and returns rows as []map[string]any. Streaming
	// large result sets is intentionally out of scope here — that's the OSDK.
	Query(ctx context.Context, sql string, args ...any) ([]map[string]any, error)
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
