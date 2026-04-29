// Package adapter implements the facade/adapter pattern from
// .claude/plans/genesis/elo_adapters.md.
//
// Every external integration in FAB (auth, queue, storage, ai, secrets, ...)
// is accessed through a Facade interface. The active implementation is chosen
// in foundry.yaml and looked up by Facade name + adapter name at startup. App
// code binds to the facade; adapters do the provider-specific work.
//
// In the Python implementation adapters are discovered via PEP 660 entry
// points. The Go equivalent is plain interface registration: each adapter's
// init() calls Register; the runtime looks the implementation up by
// (Facade, adapterName).
package adapter

// Facade names a stable contract — the abstract surface app code binds to.
//
// Names match elo_adapters.md §2:
//   auth, billing, email, queue, cache, storage, secrets, database, compute,
//   ai, task-runner, pipeline-source.
type Facade string

const (
	FacadeAuth           Facade = "auth"
	FacadeBilling        Facade = "billing"
	FacadeEmail          Facade = "email"
	FacadeQueue          Facade = "queue"
	FacadeCache          Facade = "cache"
	FacadeStorage        Facade = "storage"
	FacadeSecrets        Facade = "secrets"
	FacadeDatabase       Facade = "database"
	FacadeCompute        Facade = "compute"
	FacadeAI             Facade = "ai"
	FacadeTaskRunner     Facade = "task-runner"
	FacadePipelineSource Facade = "pipeline-source"
)

// Adapter is the marker every facade implementation embeds. Concrete
// adapters are typed (QueueAdapter, StorageAdapter, etc.) — they all satisfy
// this base contract so the registry can store them homogeneously.
type Adapter interface {
	// Facade returns the contract this adapter implements.
	Facade() Facade
	// Name identifies the adapter within its facade (e.g. "sqs", "kafka").
	Name() string
}
