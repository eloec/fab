package adapter

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sync"
)

// This file completes design rule 5 from elo_adapters.md §10: every facade
// has a "mock" adapter that records calls and supports assertions. MockQueue
// and MockSecrets live in mock.go; the remaining facades are here. App and
// service tests use these — never real providers.

// MockAuth is the in-memory auth adapter. IssueToken mints a deterministic
// token; VerifyToken accepts only tokens this instance issued.
type MockAuth struct {
	mu       sync.Mutex
	issued   map[string]AuthIdentity // token → identity
	verified []string                // every token passed to VerifyToken
}

// NewMockAuth returns an empty MockAuth.
func NewMockAuth() *MockAuth { return &MockAuth{issued: map[string]AuthIdentity{}} }

// Facade returns FacadeAuth.
func (*MockAuth) Facade() Facade { return FacadeAuth }

// Name returns "mock".
func (*MockAuth) Name() string { return "mock" }

// IssueToken mints "mock-token-<userID>" and records the identity behind it.
func (m *MockAuth) IssueToken(_ context.Context, userID string, _ int) (string, error) {
	if userID == "" {
		return "", fmt.Errorf("mock-auth: userID is empty")
	}
	token := "mock-token-" + userID
	m.mu.Lock()
	m.issued[token] = AuthIdentity{UserID: userID, Email: userID + "@mock.test", Provider: "mock"}
	m.mu.Unlock()
	return token, nil
}

// VerifyToken resolves a token previously issued by this instance.
func (m *MockAuth) VerifyToken(_ context.Context, token string) (*AuthIdentity, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.verified = append(m.verified, token)
	id, ok := m.issued[token]
	if !ok {
		return nil, fmt.Errorf("mock-auth: unknown token %q", token)
	}
	cp := id
	return &cp, nil
}

// Verified returns every token passed to VerifyToken, in call order.
func (m *MockAuth) Verified() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.verified...)
}

// MockBilling records customers, subscriptions, and invoices.
type MockBilling struct {
	mu            sync.Mutex
	customers     []string
	subscriptions map[string]string // subscription ID → plan
	cancelled     []string
	invoices      []MockInvoice
}

// MockInvoice is one recorded CreateInvoice call.
type MockInvoice struct {
	CustomerID  string
	AmountCents int
	Currency    string
}

// NewMockBilling returns an empty MockBilling.
func NewMockBilling() *MockBilling { return &MockBilling{subscriptions: map[string]string{}} }

// Facade returns FacadeBilling.
func (*MockBilling) Facade() Facade { return FacadeBilling }

// Name returns "mock".
func (*MockBilling) Name() string { return "mock" }

// CreateCustomer records email and returns a deterministic customer ID.
func (m *MockBilling) CreateCustomer(_ context.Context, email string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.customers = append(m.customers, email)
	return fmt.Sprintf("mock-cus-%d", len(m.customers)), nil
}

// Subscribe records (customer, plan) and returns the subscription ID.
func (m *MockBilling) Subscribe(_ context.Context, customerID, plan string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id := fmt.Sprintf("mock-sub-%s-%s", customerID, plan)
	m.subscriptions[id] = plan
	return id, nil
}

// CancelSubscription records the cancellation.
func (m *MockBilling) CancelSubscription(_ context.Context, subscriptionID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.subscriptions[subscriptionID]; !ok {
		return fmt.Errorf("mock-billing: unknown subscription %q", subscriptionID)
	}
	delete(m.subscriptions, subscriptionID)
	m.cancelled = append(m.cancelled, subscriptionID)
	return nil
}

// CreateInvoice records the invoice and returns its ID.
func (m *MockBilling) CreateInvoice(_ context.Context, customerID string, amountCents int, currency string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.invoices = append(m.invoices, MockInvoice{CustomerID: customerID, AmountCents: amountCents, Currency: currency})
	return fmt.Sprintf("mock-inv-%d", len(m.invoices)), nil
}

// Customers returns the emails passed to CreateCustomer.
func (m *MockBilling) Customers() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.customers...)
}

// Invoices returns every recorded invoice.
func (m *MockBilling) Invoices() []MockInvoice {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]MockInvoice(nil), m.invoices...)
}

// Cancelled returns every cancelled subscription ID.
func (m *MockBilling) Cancelled() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.cancelled...)
}

// MockEmail records every sent message so tests can assert on recipients and
// bodies ("sent emails", elo_adapters.md §10).
type MockEmail struct {
	mu   sync.Mutex
	sent []Email
}

// NewMockEmail returns an empty MockEmail.
func NewMockEmail() *MockEmail { return &MockEmail{} }

// Facade returns FacadeEmail.
func (*MockEmail) Facade() Facade { return FacadeEmail }

// Name returns "mock".
func (*MockEmail) Name() string { return "mock" }

// Send records msg and returns a deterministic message ID.
func (m *MockEmail) Send(_ context.Context, msg Email) (string, error) {
	if len(msg.To) == 0 {
		return "", fmt.Errorf("mock-email: no recipients")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sent = append(m.sent, msg)
	return fmt.Sprintf("mock-msg-%d", len(m.sent)), nil
}

// Sent returns every recorded message in send order.
func (m *MockEmail) Sent() []Email {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Email(nil), m.sent...)
}

// MockCache is a recording in-memory cache. Unlike the production "memory"
// adapter it never expires entries and records every get/set for assertions.
type MockCache struct {
	mu      sync.Mutex
	store   map[string][]byte
	gets    []string
	sets    []string
	deletes []string
}

// NewMockCache returns an empty MockCache.
func NewMockCache() *MockCache { return &MockCache{store: map[string][]byte{}} }

// Facade returns FacadeCache.
func (*MockCache) Facade() Facade { return FacadeCache }

// Name returns "mock".
func (*MockCache) Name() string { return "mock" }

// Get returns the stored value and records the key.
func (m *MockCache) Get(_ context.Context, key string) ([]byte, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.gets = append(m.gets, key)
	v, ok := m.store[key]
	if !ok {
		return nil, false, nil
	}
	return append([]byte(nil), v...), true, nil
}

// Set stores value (TTL ignored — mock entries never expire) and records the key.
func (m *MockCache) Set(_ context.Context, key string, value []byte, _ int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sets = append(m.sets, key)
	m.store[key] = append([]byte(nil), value...)
	return nil
}

// Delete removes key and records it.
func (m *MockCache) Delete(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.deletes = append(m.deletes, key)
	delete(m.store, key)
	return nil
}

// Gets returns every key passed to Get, in call order.
func (m *MockCache) Gets() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.gets...)
}

// Sets returns every key passed to Set, in call order.
func (m *MockCache) Sets() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.sets...)
}

// MockStorage records stored objects ("stored objects", elo_adapters.md §10).
type MockStorage struct {
	mu      sync.Mutex
	objects map[string][]byte
	deletes []string
}

// NewMockStorage returns an empty MockStorage.
func NewMockStorage() *MockStorage { return &MockStorage{objects: map[string][]byte{}} }

// Facade returns FacadeStorage.
func (*MockStorage) Facade() Facade { return FacadeStorage }

// Name returns "mock".
func (*MockStorage) Name() string { return "mock" }

// Put stores body under key.
func (m *MockStorage) Put(_ context.Context, key string, body []byte, _ string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.objects[key] = append([]byte(nil), body...)
	return key, nil
}

// Get returns the stored body for key.
func (m *MockStorage) Get(_ context.Context, key string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.objects[key]
	if !ok {
		return nil, fmt.Errorf("mock-storage: no object %q", key)
	}
	return append([]byte(nil), v...), nil
}

// Delete removes key.
func (m *MockStorage) Delete(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.objects, key)
	m.deletes = append(m.deletes, key)
	return nil
}

// URL returns a stable mock:// URL.
func (m *MockStorage) URL(_ context.Context, key string, _ int) (string, error) {
	return "mock://" + key, nil
}

// Stored returns the body stored under key, or nil.
func (m *MockStorage) Stored(key string) []byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]byte(nil), m.objects[key]...)
}

// Keys returns every stored key (unsorted).
func (m *MockStorage) Keys() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, 0, len(m.objects))
	for k := range m.objects {
		out = append(out, k)
	}
	return out
}

// MockDatabase records statements; Query returns canned rows seeded via SeedRows.
type MockDatabase struct {
	mu      sync.Mutex
	execs   []string
	queries []string
	rows    map[string][]map[string]any // exact SQL → rows
}

// NewMockDatabase returns an empty MockDatabase.
func NewMockDatabase() *MockDatabase { return &MockDatabase{rows: map[string][]map[string]any{}} }

// Facade returns FacadeDatabase.
func (*MockDatabase) Facade() Facade { return FacadeDatabase }

// Name returns "mock".
func (*MockDatabase) Name() string { return "mock" }

// DSN returns a placeholder DSN.
func (*MockDatabase) DSN() string { return "mock://in-memory" }

// Ping always succeeds.
func (*MockDatabase) Ping(context.Context) error { return nil }

// Exec records the statement.
func (m *MockDatabase) Exec(_ context.Context, sql string, _ ...any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.execs = append(m.execs, sql)
	return nil
}

// Query records the statement and returns rows seeded via SeedRows.
func (m *MockDatabase) Query(_ context.Context, sql string, _ ...any) ([]map[string]any, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.queries = append(m.queries, sql)
	return append([]map[string]any(nil), m.rows[sql]...), nil
}

// SeedRows sets the canned result for one exact SQL string.
func (m *MockDatabase) SeedRows(sql string, rows []map[string]any) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rows[sql] = rows
}

// Execs returns every Exec statement in call order.
func (m *MockDatabase) Execs() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.execs...)
}

// Queries returns every Query statement in call order.
func (m *MockDatabase) Queries() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.queries...)
}

// MockCompute records deploys/scales/destroys.
type MockCompute struct {
	mu        sync.Mutex
	workloads map[string]Workload
	destroyed []string
}

// NewMockCompute returns an empty MockCompute.
func NewMockCompute() *MockCompute { return &MockCompute{workloads: map[string]Workload{}} }

// Facade returns FacadeCompute.
func (*MockCompute) Facade() Facade { return FacadeCompute }

// Name returns "mock".
func (*MockCompute) Name() string { return "mock" }

// Deploy records w.
func (m *MockCompute) Deploy(_ context.Context, w Workload) error {
	if w.Name == "" {
		return fmt.Errorf("mock-compute: workload name is empty")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.workloads[w.Name] = w
	return nil
}

// Scale adjusts the recorded replica count.
func (m *MockCompute) Scale(_ context.Context, name string, replicas int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	w, ok := m.workloads[name]
	if !ok {
		return fmt.Errorf("mock-compute: unknown workload %q", name)
	}
	w.Replicas = replicas
	m.workloads[name] = w
	return nil
}

// Destroy removes the workload.
func (m *MockCompute) Destroy(_ context.Context, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.workloads, name)
	m.destroyed = append(m.destroyed, name)
	return nil
}

// Status reports "running" for deployed workloads, "absent" otherwise.
func (m *MockCompute) Status(_ context.Context, name string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.workloads[name]; ok {
		return "running", nil
	}
	return "absent", nil
}

// Deployed returns the recorded workload for name and whether it exists.
func (m *MockCompute) Deployed(name string) (Workload, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	w, ok := m.workloads[name]
	return w, ok
}

// MockAI records prompts and returns canned deterministic completions.
// Responses queued via Respond are returned first; once drained, Generate
// falls back to a deterministic digest of the prompt so unseeded tests still
// get stable output.
type MockAI struct {
	mu      sync.Mutex
	prompts []string
	queue   []string
}

// NewMockAI returns an empty MockAI.
func NewMockAI() *MockAI { return &MockAI{} }

// Facade returns FacadeAI.
func (*MockAI) Facade() Facade { return FacadeAI }

// Name returns "mock".
func (*MockAI) Name() string { return "mock" }

// Respond queues canned completions returned by subsequent Generate calls.
func (m *MockAI) Respond(completions ...string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.queue = append(m.queue, completions...)
}

// Generate records the prompt and returns the next canned completion, or a
// deterministic placeholder derived from the prompt hash.
func (m *MockAI) Generate(_ context.Context, prompt string, _ AIOptions) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.prompts = append(m.prompts, prompt)
	if len(m.queue) > 0 {
		head := m.queue[0]
		m.queue = m.queue[1:]
		return head, nil
	}
	sum := sha256.Sum256([]byte(prompt))
	return "mock-completion-" + hex.EncodeToString(sum[:4]), nil
}

// Prompts returns every prompt passed to Generate.
func (m *MockAI) Prompts() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.prompts...)
}

// MockTaskRunner records recipe runs.
type MockTaskRunner struct {
	mu      sync.Mutex
	recipes []string // names List reports
	runs    []MockTaskRun
}

// MockTaskRun is one recorded Run call.
type MockTaskRun struct {
	Recipe string
	Args   []string
}

// NewMockTaskRunner returns a MockTaskRunner reporting recipes from List.
func NewMockTaskRunner(recipes ...string) *MockTaskRunner {
	return &MockTaskRunner{recipes: recipes}
}

// Facade returns FacadeTaskRunner.
func (*MockTaskRunner) Facade() Facade { return FacadeTaskRunner }

// Name returns "mock".
func (*MockTaskRunner) Name() string { return "mock" }

// Run records the invocation and returns a deterministic transcript line.
func (m *MockTaskRunner) Run(_ context.Context, recipe string, args []string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.runs = append(m.runs, MockTaskRun{Recipe: recipe, Args: append([]string(nil), args...)})
	return "mock-run: " + recipe, nil
}

// List returns the configured recipe names.
func (m *MockTaskRunner) List(context.Context) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.recipes...), nil
}

// Runs returns every recorded Run call.
func (m *MockTaskRunner) Runs() []MockTaskRun {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]MockTaskRun(nil), m.runs...)
}

func init() {
	// Mock registrations for the facades not covered by mock.go (queue and
	// secrets register there). Every facade must have a mock — design rule 5.
	Default().Register(FacadeAuth, "mock", func(Config) (Adapter, error) { return NewMockAuth(), nil })
	Default().Register(FacadeBilling, "mock", func(Config) (Adapter, error) { return NewMockBilling(), nil })
	Default().Register(FacadeEmail, "mock", func(Config) (Adapter, error) { return NewMockEmail(), nil })
	Default().Register(FacadeCache, "mock", func(Config) (Adapter, error) { return NewMockCache(), nil })
	Default().Register(FacadeStorage, "mock", func(Config) (Adapter, error) { return NewMockStorage(), nil })
	Default().Register(FacadeDatabase, "mock", func(Config) (Adapter, error) { return NewMockDatabase(), nil })
	Default().Register(FacadeCompute, "mock", func(Config) (Adapter, error) { return NewMockCompute(), nil })
	Default().Register(FacadeAI, "mock", func(Config) (Adapter, error) { return NewMockAI(), nil })
	Default().Register(FacadeTaskRunner, "mock", func(Config) (Adapter, error) { return NewMockTaskRunner(), nil })
}
