package adapter

import "context"

// This file completes the facade set from elo_adapters.md §2. Each facade is
// a small Go interface mirroring the operations the plans show for its owner
// layer: billing (meta-billing), email (meta-comms), cache (meta-data),
// compute (meta-compute), task-runner (meta-devops).

// BillingFacade is the contract for billing providers (stripe / recurly).
// Owned by meta-billing. The surface mirrors the Plan/Subscription/Invoice
// objects from elo_ontology.md §5.
type BillingFacade interface {
	Adapter
	// CreateCustomer registers a billable customer and returns its provider ID.
	CreateCustomer(ctx context.Context, email string) (string, error)
	// Subscribe puts customerID on plan and returns the subscription ID.
	Subscribe(ctx context.Context, customerID, plan string) (string, error)
	// CancelSubscription ends the subscription.
	CancelSubscription(ctx context.Context, subscriptionID string) error
	// CreateInvoice bills the customer and returns the invoice ID.
	CreateInvoice(ctx context.Context, customerID string, amountCents int, currency string) (string, error)
}

// Email is one outbound message handed to an EmailFacade.
type Email struct {
	From     string
	To       []string
	Subject  string
	TextBody string
	HTMLBody string
	Headers  map[string]string
}

// EmailFacade is the contract for email providers (ses / sendgrid / mailgun /
// smtp). Owned by meta-comms.
type EmailFacade interface {
	Adapter
	// Send delivers msg and returns the provider message ID.
	Send(ctx context.Context, msg Email) (string, error)
}

// CacheFacade is the contract for cache providers (elasticache / redis /
// memcached / memory). Owned by meta-data.
type CacheFacade interface {
	Adapter
	// Get returns the cached value and whether it was present (and unexpired).
	Get(ctx context.Context, key string) ([]byte, bool, error)
	// Set stores value under key. ttlSeconds <= 0 means no expiry.
	Set(ctx context.Context, key string, value []byte, ttlSeconds int) error
	// Delete removes key. Deleting an absent key is not an error.
	Delete(ctx context.Context, key string) error
}

// Workload describes one deployable unit handed to a ComputeFacade. It is the
// runtime shape of an assembly's compute block (elo_apps.md §4: adapters.compute).
type Workload struct {
	Name     string
	Image    string
	Replicas int
	Env      map[string]string
}

// ComputeFacade is the contract for compute providers (kubernetes / ecs /
// cloud-run). Owned by meta-compute.
type ComputeFacade interface {
	Adapter
	Deploy(ctx context.Context, w Workload) error
	Scale(ctx context.Context, name string, replicas int) error
	Destroy(ctx context.Context, name string) error
	// Status returns a provider-specific state string ("running", "pending", ...).
	Status(ctx context.Context, name string) (string, error)
}

// TaskRunnerFacade is the contract for task runners (just / invoke / make).
// Owned by meta-devops (elo_tasks.md).
type TaskRunnerFacade interface {
	Adapter
	// Run executes one recipe and returns its combined output.
	Run(ctx context.Context, recipe string, args []string) (string, error)
	// List returns the recipe names the runner knows about.
	List(ctx context.Context) ([]string, error)
}
