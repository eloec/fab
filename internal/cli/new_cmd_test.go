package cli

import (
	"bytes"
	"encoding/json"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fab-oss/foundry/internal/app"
	"github.com/fab-oss/foundry/internal/layer"
	"github.com/fab-oss/foundry/internal/ontology"
)

// setupNewFoundry creates a minimal foundry for `fab new` tests. adapters.ai
// is configured so --describe-driven name derivation is active.
func setupNewFoundry(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	manifest := `apiVersion: fab/v1
kind: Foundry
metadata: { name: acme }
spec:
  layers:
    - { name: meta-elo }
  adapters:
    ai: local
`
	if err := os.WriteFile(filepath.Join(root, "foundry.yaml"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "layers"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAB_ROOT", root)
	return root
}

func execNew(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var buf bytes.Buffer
	cmd := newNewCmd()
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return buf.String(), err
}

// assertGoParses runs the generated Go source through go/parser — the
// scaffold contract is "everything generated must be valid Go" even though
// the temp foundry lives outside the module.
func assertGoParses(t *testing.T, path string) {
	t.Helper()
	if _, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.AllErrors); err != nil {
		body, _ := os.ReadFile(path)
		t.Errorf("generated Go does not parse: %v\n%s", err, body)
	}
}

func assertExists(t *testing.T, root string, rels ...string) {
	t.Helper()
	for _, rel := range rels {
		if _, err := os.Stat(filepath.Join(root, rel)); err != nil {
			t.Errorf("expected scaffold file %s: %v", rel, err)
		}
	}
}

func TestNewLayerScaffold(t *testing.T) {
	root := setupNewFoundry(t)
	if _, err := execNew(t, "layer", "meta-marine", "--describe", "AIS vessel tracking with provider feeds"); err != nil {
		t.Fatal(err)
	}
	assertExists(t, root,
		"layers/meta-marine/layer.yaml",
		"layers/meta-marine/schema/objects/.gitkeep",
		"layers/meta-marine/schema/objects/vessel.yaml",
		"layers/meta-marine/idl/proto/marine/v1/marine_service.proto",
		"layers/meta-marine/packages/go/marine_service/service.go",
		"layers/meta-marine/justfile",
		"layers/meta-marine/pipelines/.gitkeep",
		"layers/meta-marine/infra/main.tf",
		"layers/meta-marine/infra/variables.tf",
		"layers/meta-marine/CLAUDE.md",
	)

	// layer.yaml parses with the production parser and carries the right
	// origin + dependencies.
	m, err := layer.LoadFromLayerDir(filepath.Join(root, "layers", "meta-marine"))
	if err != nil {
		t.Fatal(err)
	}
	if m.Metadata.Origin != layer.OriginLocal {
		t.Errorf("origin = %q", m.Metadata.Origin)
	}
	deps := map[string]bool{}
	for _, d := range m.Spec.DependsOn {
		deps[d.Name] = true
	}
	if !deps["meta-elo"] || !deps["meta-core"] {
		t.Errorf("dependsOn: %v", m.Spec.DependsOn)
	}

	// The example object derives from the description ("vessel" → Vessel)
	// because adapters.ai is configured.
	schema, err := ontology.LoadDir(filepath.Join(root, "layers", "meta-marine", "schema"))
	if err != nil {
		t.Fatal(err)
	}
	if len(schema.ObjectTypes) != 1 || schema.ObjectTypes[0].Metadata.Name != "Vessel" {
		t.Errorf("example object: %+v", schema.ObjectTypes)
	}

	// Proto names the derived service.
	proto, _ := os.ReadFile(filepath.Join(root, "layers/meta-marine/idl/proto/marine/v1/marine_service.proto"))
	if !strings.Contains(string(proto), "service VesselService") || !strings.Contains(string(proto), `syntax = "proto3"`) {
		t.Errorf("proto skeleton:\n%s", proto)
	}

	// The Go service stub parses and follows the Registry pattern.
	stubPath := filepath.Join(root, "layers/meta-marine/packages/go/marine_service/service.go")
	assertGoParses(t, stubPath)
	stub, _ := os.ReadFile(stubPath)
	if !strings.Contains(string(stub), "service.Default.Register") {
		t.Errorf("service stub should register into internal/service:\n%s", stub)
	}
}

func TestNewLayerWithoutDescribeDerivesFromName(t *testing.T) {
	root := setupNewFoundry(t)
	if _, err := execNew(t, "layer", "meta-orders"); err != nil {
		t.Fatal(err)
	}
	schema, err := ontology.LoadDir(filepath.Join(root, "layers", "meta-orders", "schema"))
	if err != nil {
		t.Fatal(err)
	}
	if len(schema.ObjectTypes) != 1 || schema.ObjectTypes[0].Metadata.Name != "Order" {
		t.Errorf("example object: %+v", schema.ObjectTypes)
	}
}

func TestNewLayerRefusesOverwrite(t *testing.T) {
	setupNewFoundry(t)
	if _, err := execNew(t, "layer", "meta-marine"); err != nil {
		t.Fatal(err)
	}
	if _, err := execNew(t, "layer", "meta-marine"); err == nil {
		t.Fatal("second scaffold should refuse to overwrite")
	}
	// JSON mode → structured envelope with fix.
	globalJSON = true
	defer func() { globalJSON = false }()
	out, err := execNew(t, "layer", "meta-marine")
	if err != nil {
		t.Fatal(err)
	}
	var resp struct {
		Status string `json:"status"`
		Errors []struct {
			Code string         `json:"code"`
			Fix  map[string]any `json:"fix"`
		} `json:"errors"`
	}
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if resp.Status != "error" || resp.Errors[0].Code != "ALREADY_EXISTS" || resp.Errors[0].Fix == nil {
		t.Errorf("envelope: %s", out)
	}
}

func TestNewAppScaffold(t *testing.T) {
	root := setupNewFoundry(t)
	globalJSON = true
	defer func() { globalJSON = false }()
	out, err := execNew(t, "app", "customer-portal",
		"--binds", "Customer,Order",
		"--describe", "Self-service portal handling order events and user sessions")
	if err != nil {
		t.Fatal(err)
	}
	var resp struct {
		Status string `json:"status"`
		Data   struct {
			Created []string `json:"created"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if resp.Status != "ok" || len(resp.Data.Created) != 3 {
		t.Errorf("envelope: %s", out)
	}
	assertExists(t, root,
		"apps/customer-portal/app.yaml",
		"apps/customer-portal/src/main.go",
		"apps/customer-portal/CLAUDE.md",
	)

	m, err := app.LoadFromAppDir(filepath.Join(root, "apps", "customer-portal"))
	if err != nil {
		t.Fatal(err)
	}
	if m.Spec.Binds == nil || len(m.Spec.Binds.Reads) != 2 || m.Spec.Binds.Reads[0] != "Customer" {
		t.Errorf("binds: %+v", m.Spec.Binds)
	}
	// "events" → queue, "sessions" → cache (inferred from describe).
	if m.Spec.Resources["events"].Type != "queue" {
		t.Errorf("resources: %+v", m.Spec.Resources)
	}
	if m.Spec.Resources["sessions"].Type != "cache" {
		t.Errorf("resources: %+v", m.Spec.Resources)
	}
	if m.Spec.Ontology == nil || m.Spec.Ontology.Name != "acme" {
		t.Errorf("ontology binding: %+v", m.Spec.Ontology)
	}
	assertGoParses(t, filepath.Join(root, "apps/customer-portal/src/main.go"))
}

func TestNewPipelineScaffold(t *testing.T) {
	root := setupNewFoundry(t)
	// A resolvable target type in the foundry's own schema/.
	customer := `apiVersion: fab/v1
kind: ObjectType
metadata: { name: Customer }
spec:
  primaryKey: id
  properties:
    - { name: id, type: string }
    - { name: email, type: string }
    - { name: tier, type: string }
`
	if err := os.MkdirAll(filepath.Join(root, "schema", "objects"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "schema", "objects", "customer.yaml"), []byte(customer), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := execNew(t, "pipeline", "sync_customers", "--source", "database", "--target", "Customer"); err != nil {
		t.Fatal(err)
	}
	assertExists(t, root, "pipelines/sync_customers.yaml", "pipelines/CLAUDE.md")

	parsed, err := ontology.LoadDir(filepath.Join(root, "pipelines"))
	if err != nil {
		t.Fatal(err)
	}
	if len(parsed.Pipelines) != 1 {
		t.Fatalf("pipelines parsed: %d", len(parsed.Pipelines))
	}
	p := parsed.Pipelines[0]
	if p.Spec.Source.Adapter != "database" || p.Spec.Target.ObjectType != "Customer" {
		t.Errorf("pipeline: %+v", p.Spec)
	}
	// Mapping stub derives from Customer's properties.
	if p.Spec.Target.Mapping["email"] != "source.email" || p.Spec.Target.Mapping["tier"] != "source.tier" {
		t.Errorf("mapping: %v", p.Spec.Target.Mapping)
	}
	if p.Spec.Mode != "upsert" || p.Spec.EditPolicy != "respect" {
		t.Errorf("mode/editPolicy: %s/%s", p.Spec.Mode, p.Spec.EditPolicy)
	}

	// Unknown source type → structured failure.
	if _, err := execNew(t, "pipeline", "bad", "--source", "carrier-pigeon", "--target", "Customer"); err == nil {
		t.Error("unknown source should fail")
	}
	// Existing pipeline → refuse.
	if _, err := execNew(t, "pipeline", "sync_customers", "--source", "database", "--target", "Customer"); err == nil {
		t.Error("existing pipeline should refuse overwrite")
	}
}

func TestNewAdapterScaffold(t *testing.T) {
	root := setupNewFoundry(t)
	if _, err := execNew(t, "layer", "meta-events"); err != nil {
		t.Fatal(err)
	}
	if _, err := execNew(t, "adapter", "meta-events", "pulsar", "--facade", "queue"); err != nil {
		t.Fatal(err)
	}
	pkgDir := "layers/meta-events/packages/go/adapter_pulsar"
	assertExists(t, root,
		pkgDir+"/adapter.go",
		pkgDir+"/adapter_test.go",
		pkgDir+"/CLAUDE.md",
	)
	assertGoParses(t, filepath.Join(root, pkgDir, "adapter.go"))
	assertGoParses(t, filepath.Join(root, pkgDir, "adapter_test.go"))

	body, _ := os.ReadFile(filepath.Join(root, pkgDir, "adapter.go"))
	for _, want := range []string{
		"adapter.FacadeQueue", "NotImplementedError",
		"func (a *PulsarAdapter) Publish", "func (a *PulsarAdapter) Subscribe",
		"func (a *PulsarAdapter) CreateQueue", "func (a *PulsarAdapter) DeleteQueue",
		"adapter.Default().Register",
	} {
		if !strings.Contains(string(body), want) {
			t.Errorf("adapter.go missing %q", want)
		}
	}
	testBody, _ := os.ReadFile(filepath.Join(root, pkgDir, "adapter_test.go"))
	if !strings.Contains(string(testBody), "var _ adapter.QueueFacade = (*PulsarAdapter)(nil)") {
		t.Errorf("test should assert interface satisfaction:\n%s", testBody)
	}

	// layer.yaml gained the implementation under provides.adapters.
	m, err := layer.LoadFromLayerDir(filepath.Join(root, "layers", "meta-events"))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, a := range m.Spec.Provides.Adapters {
		if a.Facade == "queue" && containsName(a.Implementations, "pulsar") {
			found = true
		}
	}
	if !found {
		t.Errorf("provides.adapters not updated: %+v", m.Spec.Provides.Adapters)
	}

	// Unknown facade and missing layer fail with structured errors.
	if _, err := execNew(t, "adapter", "meta-events", "x", "--facade", "telepathy"); err == nil {
		t.Error("unknown facade should fail")
	}
	if _, err := execNew(t, "adapter", "meta-ghost", "x", "--facade", "queue"); err == nil {
		t.Error("missing layer should fail")
	}
	// Re-scaffold refuses.
	if _, err := execNew(t, "adapter", "meta-events", "pulsar", "--facade", "queue"); err == nil {
		t.Error("existing adapter package should refuse overwrite")
	}
}

// TestNewAdapterEveryFacadeParses scaffolds one adapter per facade template
// and parses the generated Go — the whole table must produce valid code.
func TestNewAdapterEveryFacadeParses(t *testing.T) {
	root := setupNewFoundry(t)
	if _, err := execNew(t, "layer", "meta-all"); err != nil {
		t.Fatal(err)
	}
	for facade := range facadeTemplates {
		name := "prov" + strings.ReplaceAll(facade, "-", "")
		if _, err := execNew(t, "adapter", "meta-all", name, "--facade", facade); err != nil {
			t.Fatalf("%s: %v", facade, err)
		}
		dir := filepath.Join(root, "layers/meta-all/packages/go/adapter_"+name)
		assertGoParses(t, filepath.Join(dir, "adapter.go"))
		assertGoParses(t, filepath.Join(dir, "adapter_test.go"))
	}
}

func TestNewHookScaffold(t *testing.T) {
	root := setupNewFoundry(t)
	if _, err := execNew(t, "layer", "meta-marine"); err != nil {
		t.Fatal(err)
	}
	if _, err := execNew(t, "hook", "validate_mmsi",
		"--layer", "meta-marine", "--type", "pre-action", "--target-action", "TrackVessel"); err != nil {
		t.Fatal(err)
	}
	assertExists(t, root,
		"layers/meta-marine/schema/hooks/validate_mmsi.yaml",
		"layers/meta-marine/packages/go/hooks/validate_mmsi.go",
		"layers/meta-marine/packages/go/hooks/CLAUDE.md",
	)

	// The hook YAML parses with the production schema parser.
	schema, err := ontology.LoadDir(filepath.Join(root, "layers/meta-marine/schema"))
	if err != nil {
		t.Fatal(err)
	}
	if len(schema.Hooks) != 1 {
		t.Fatalf("hooks parsed: %d", len(schema.Hooks))
	}
	h := schema.Hooks[0]
	if h.Spec.Type != "pre-action" || h.Spec.Target.Action != "TrackVessel" {
		t.Errorf("hook spec: %+v", h.Spec)
	}
	if h.Spec.OnAbort == nil || h.Spec.OnAbort.ErrorCode != "VALIDATE_MMSI" {
		t.Errorf("pre-action hook needs on_abort: %+v", h.Spec.OnAbort)
	}

	// The Go stub parses and has the typed-context signature.
	stubPath := filepath.Join(root, "layers/meta-marine/packages/go/hooks/validate_mmsi.go")
	assertGoParses(t, stubPath)
	stub, _ := os.ReadFile(stubPath)
	if !strings.Contains(string(stub), "func ValidateMmsi(ctx context.Context, hctx hook.PreActionContext) error") {
		t.Errorf("stub signature:\n%s", stub)
	}

	// on-object-updated needs --target-object; wrong flags fail structurally.
	if _, err := execNew(t, "hook", "sync_risk", "--layer", "meta-marine", "--type", "on-object-updated"); err == nil {
		t.Error("missing --target-object should fail")
	}
	if _, err := execNew(t, "hook", "h2", "--layer", "meta-marine", "--type", "mid-action", "--target-action", "X"); err == nil {
		t.Error("unknown hook type should fail")
	}

	// Every hook type generates a parsing stub with the right context.
	cases := []struct {
		hookType string
		flag     string
		value    string
		ctxType  string
	}{
		{"post-action", "--target-action", "TrackVessel", "hook.PostActionContext"},
		{"on-object-updated", "--target-object", "Vessel", "hook.ObjectUpdatedContext"},
		{"on-event", "--target-event", "VesselMoved", "hook.EventContext"},
	}
	for i, tc := range cases {
		name := "hook_case_" + string(rune('a'+i))
		if _, err := execNew(t, "hook", name, "--layer", "meta-marine", "--type", tc.hookType, tc.flag, tc.value); err != nil {
			t.Fatalf("%s: %v", tc.hookType, err)
		}
		p := filepath.Join(root, "layers/meta-marine/packages/go/hooks", name+".go")
		assertGoParses(t, p)
		b, _ := os.ReadFile(p)
		if !strings.Contains(string(b), tc.ctxType) {
			t.Errorf("%s stub should use %s", tc.hookType, tc.ctxType)
		}
	}
}
