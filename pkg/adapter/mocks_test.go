package adapter_test

import (
	"context"
	"testing"

	"github.com/fab-oss/foundry/pkg/adapter"
)

// TestEveryFacadeHasMock is design rule 5 (elo_adapters.md §10): every facade
// builds a "mock" adapter that satisfies its facade interface.
func TestEveryFacadeHasMock(t *testing.T) {
	cases := []struct {
		facade adapter.Facade
		check  func(adapter.Adapter) bool
	}{
		{adapter.FacadeAuth, func(a adapter.Adapter) bool { _, ok := a.(adapter.AuthFacade); return ok }},
		{adapter.FacadeBilling, func(a adapter.Adapter) bool { _, ok := a.(adapter.BillingFacade); return ok }},
		{adapter.FacadeEmail, func(a adapter.Adapter) bool { _, ok := a.(adapter.EmailFacade); return ok }},
		{adapter.FacadeQueue, func(a adapter.Adapter) bool { _, ok := a.(adapter.QueueFacade); return ok }},
		{adapter.FacadeCache, func(a adapter.Adapter) bool { _, ok := a.(adapter.CacheFacade); return ok }},
		{adapter.FacadeStorage, func(a adapter.Adapter) bool { _, ok := a.(adapter.StorageFacade); return ok }},
		{adapter.FacadeSecrets, func(a adapter.Adapter) bool { _, ok := a.(adapter.SecretsFacade); return ok }},
		{adapter.FacadeDatabase, func(a adapter.Adapter) bool { _, ok := a.(adapter.DatabaseFacade); return ok }},
		{adapter.FacadeCompute, func(a adapter.Adapter) bool { _, ok := a.(adapter.ComputeFacade); return ok }},
		{adapter.FacadeAI, func(a adapter.Adapter) bool { _, ok := a.(adapter.AIFacade); return ok }},
		{adapter.FacadeTaskRunner, func(a adapter.Adapter) bool { _, ok := a.(adapter.TaskRunnerFacade); return ok }},
	}
	for _, tc := range cases {
		t.Run(string(tc.facade), func(t *testing.T) {
			a, err := adapter.Default().Build(tc.facade, "mock", nil)
			if err != nil {
				t.Fatal(err)
			}
			if !tc.check(a) {
				t.Errorf("mock for %s does not satisfy its facade interface", tc.facade)
			}
			if a.Name() != "mock" {
				t.Errorf("Name() = %q", a.Name())
			}
		})
	}
}

func TestMockAuthRecordsVerifications(t *testing.T) {
	ctx := context.Background()
	m := adapter.NewMockAuth()
	tok, err := m.IssueToken(ctx, "u1", 60)
	if err != nil {
		t.Fatal(err)
	}
	id, err := m.VerifyToken(ctx, tok)
	if err != nil || id.UserID != "u1" {
		t.Fatalf("verify: %v %v", id, err)
	}
	if _, err := m.VerifyToken(ctx, "forged"); err == nil {
		t.Error("forged token should fail")
	}
	if got := m.Verified(); len(got) != 2 || got[0] != tok {
		t.Errorf("verified calls: %v", got)
	}
}

func TestMockBillingRecordsLifecycle(t *testing.T) {
	ctx := context.Background()
	m := adapter.NewMockBilling()
	cus, _ := m.CreateCustomer(ctx, "ops@acme.test")
	sub, _ := m.Subscribe(ctx, cus, "pro")
	if _, err := m.CreateInvoice(ctx, cus, 4200, "usd"); err != nil {
		t.Fatal(err)
	}
	if err := m.CancelSubscription(ctx, sub); err != nil {
		t.Fatal(err)
	}
	if got := m.Customers(); len(got) != 1 || got[0] != "ops@acme.test" {
		t.Errorf("customers: %v", got)
	}
	if inv := m.Invoices(); len(inv) != 1 || inv[0].AmountCents != 4200 {
		t.Errorf("invoices: %v", inv)
	}
	if c := m.Cancelled(); len(c) != 1 || c[0] != sub {
		t.Errorf("cancelled: %v", c)
	}
	if err := m.CancelSubscription(ctx, "unknown"); err == nil {
		t.Error("cancelling unknown subscription should fail")
	}
}

func TestMockEmailRecordsSentMessages(t *testing.T) {
	m := adapter.NewMockEmail()
	if _, err := m.Send(context.Background(), adapter.Email{To: []string{"a@x"}, Subject: "hi", TextBody: "body"}); err != nil {
		t.Fatal(err)
	}
	sent := m.Sent()
	if len(sent) != 1 || sent[0].Subject != "hi" {
		t.Errorf("sent: %v", sent)
	}
	if _, err := m.Send(context.Background(), adapter.Email{}); err == nil {
		t.Error("no recipients should fail")
	}
}

func TestMockCacheRecordsGetsAndSets(t *testing.T) {
	ctx := context.Background()
	m := adapter.NewMockCache()
	if err := m.Set(ctx, "k", []byte("v"), 10); err != nil {
		t.Fatal(err)
	}
	v, ok, _ := m.Get(ctx, "k")
	if !ok || string(v) != "v" {
		t.Errorf("get: %q %v", v, ok)
	}
	if _, ok, _ := m.Get(ctx, "absent"); ok {
		t.Error("absent key should miss")
	}
	if got := m.Sets(); len(got) != 1 || got[0] != "k" {
		t.Errorf("sets: %v", got)
	}
	if got := m.Gets(); len(got) != 2 {
		t.Errorf("gets: %v", got)
	}
}

func TestMockStorageRecordsObjects(t *testing.T) {
	ctx := context.Background()
	m := adapter.NewMockStorage()
	if _, err := m.Put(ctx, "a/b.txt", []byte("data"), "text/plain"); err != nil {
		t.Fatal(err)
	}
	if string(m.Stored("a/b.txt")) != "data" {
		t.Errorf("stored: %q", m.Stored("a/b.txt"))
	}
	got, err := m.Get(ctx, "a/b.txt")
	if err != nil || string(got) != "data" {
		t.Fatalf("get: %q %v", got, err)
	}
	url, _ := m.URL(ctx, "a/b.txt", 60)
	if url != "mock://a/b.txt" {
		t.Errorf("url: %q", url)
	}
	if err := m.Delete(ctx, "a/b.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Get(ctx, "a/b.txt"); err == nil {
		t.Error("deleted object should be gone")
	}
}

func TestMockDatabaseRecordsStatements(t *testing.T) {
	ctx := context.Background()
	m := adapter.NewMockDatabase()
	m.SeedRows("SELECT * FROM users", []map[string]any{{"id": "u1"}})
	if err := m.Exec(ctx, "DELETE FROM users"); err != nil {
		t.Fatal(err)
	}
	rows, err := m.Query(ctx, "SELECT * FROM users")
	if err != nil || len(rows) != 1 || rows[0]["id"] != "u1" {
		t.Fatalf("query: %v %v", rows, err)
	}
	if got := m.Execs(); len(got) != 1 || got[0] != "DELETE FROM users" {
		t.Errorf("execs: %v", got)
	}
	if got := m.Queries(); len(got) != 1 {
		t.Errorf("queries: %v", got)
	}
}

func TestMockComputeRecordsWorkloads(t *testing.T) {
	ctx := context.Background()
	m := adapter.NewMockCompute()
	if err := m.Deploy(ctx, adapter.Workload{Name: "api", Image: "acme/api:1", Replicas: 2}); err != nil {
		t.Fatal(err)
	}
	if err := m.Scale(ctx, "api", 5); err != nil {
		t.Fatal(err)
	}
	w, ok := m.Deployed("api")
	if !ok || w.Replicas != 5 {
		t.Errorf("deployed: %v %v", w, ok)
	}
	st, _ := m.Status(ctx, "api")
	if st != "running" {
		t.Errorf("status: %q", st)
	}
	if err := m.Destroy(ctx, "api"); err != nil {
		t.Fatal(err)
	}
	if st, _ := m.Status(ctx, "api"); st != "absent" {
		t.Errorf("status after destroy: %q", st)
	}
}

func TestMockAIReturnsCannedDeterministicOutput(t *testing.T) {
	ctx := context.Background()
	m := adapter.NewMockAI()
	m.Respond(`{"risk_score": 12}`)
	out, err := m.Generate(ctx, "assess risk", adapter.AIOptions{})
	if err != nil || out != `{"risk_score": 12}` {
		t.Fatalf("canned: %q %v", out, err)
	}
	// Drained queue → deterministic fallback, stable across calls.
	a, _ := m.Generate(ctx, "same prompt", adapter.AIOptions{})
	b, _ := m.Generate(ctx, "same prompt", adapter.AIOptions{})
	if a != b {
		t.Errorf("fallback not deterministic: %q vs %q", a, b)
	}
	if got := m.Prompts(); len(got) != 3 || got[0] != "assess risk" {
		t.Errorf("prompts: %v", got)
	}
}

func TestMockTaskRunnerRecordsRuns(t *testing.T) {
	ctx := context.Background()
	m := adapter.NewMockTaskRunner("onboard", "doctor")
	if _, err := m.Run(ctx, "onboard", []string{"--fast"}); err != nil {
		t.Fatal(err)
	}
	runs := m.Runs()
	if len(runs) != 1 || runs[0].Recipe != "onboard" || runs[0].Args[0] != "--fast" {
		t.Errorf("runs: %v", runs)
	}
	list, _ := m.List(ctx)
	if len(list) != 2 || list[1] != "doctor" {
		t.Errorf("list: %v", list)
	}
}
