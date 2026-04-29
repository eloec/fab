package layer_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/fab-oss/foundry/internal/layer"
)

func TestParseRangeMatches(t *testing.T) {
	r, err := layer.ParseRange(">=1.0.0, <2.0.0")
	if err != nil {
		t.Fatal(err)
	}
	for _, ok := range []string{"1.0.0", "1.5.0", "1.99.99"} {
		v, _ := layer.ParseSemVer(ok)
		if !r.Matches(v) {
			t.Errorf("%s should match", ok)
		}
	}
	for _, no := range []string{"0.9.0", "2.0.0", "2.5.0"} {
		v, _ := layer.ParseSemVer(no)
		if r.Matches(v) {
			t.Errorf("%s should not match", no)
		}
	}
}

func TestSemVerCmp(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"1.0.0", "1.0.0", 0},
		{"1.0.0", "1.0.1", -1},
		{"1.1.0", "1.0.99", 1},
		{"1.0.0-rc1", "1.0.0", -1}, // pre-release < release
	}
	for _, c := range cases {
		va, _ := layer.ParseSemVer(c.a)
		vb, _ := layer.ParseSemVer(c.b)
		if got := va.Cmp(vb); got != c.want {
			t.Errorf("Cmp(%s, %s) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}

// scaffoldLayers writes layer.yaml files under <root>/layers/<name>/.
func scaffoldLayers(t *testing.T, root string, manifests map[string]string) {
	t.Helper()
	for name, body := range manifests {
		dir := filepath.Join(root, "layers", name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "layer.yaml"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestResolveTopologicalOrder(t *testing.T) {
	root := t.TempDir()
	scaffoldLayers(t, root, map[string]string{
		"meta-elo": `apiVersion: fab/v1
kind: Layer
metadata: { name: meta-elo, version: 1.0.0, origin: upstream }
spec: {}
`,
		"meta-core": `apiVersion: fab/v1
kind: Layer
metadata: { name: meta-core, version: 1.0.0, origin: upstream }
spec:
  dependsOn:
    - { name: meta-elo, version: ">=1.0.0, <2.0.0" }
`,
		"meta-auth": `apiVersion: fab/v1
kind: Layer
metadata: { name: meta-auth, version: 1.2.0, origin: upstream }
spec:
  dependsOn:
    - { name: meta-elo,  version: ">=1.0.0, <2.0.0" }
    - { name: meta-core, version: ">=1.0.0, <2.0.0" }
`,
	})
	plan, err := layer.Resolver{Root: root}.Resolve()
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if got, want := len(plan.Order), 3; got != want {
		t.Fatalf("order len: got %d want %d", got, want)
	}
	// meta-elo must come first; meta-auth must come after meta-core.
	pos := map[string]int{}
	for i, m := range plan.Order {
		pos[m.Metadata.Name] = i
	}
	if pos["meta-elo"] >= pos["meta-core"] {
		t.Errorf("meta-elo should precede meta-core")
	}
	if pos["meta-core"] >= pos["meta-auth"] {
		t.Errorf("meta-core should precede meta-auth")
	}
}

func TestResolveErrorsOnMissingDep(t *testing.T) {
	root := t.TempDir()
	scaffoldLayers(t, root, map[string]string{
		"meta-auth": `apiVersion: fab/v1
kind: Layer
metadata: { name: meta-auth, version: 1.0.0 }
spec:
  dependsOn:
    - { name: meta-core, version: ">=1.0.0" }
`,
	})
	if _, err := (layer.Resolver{Root: root}).Resolve(); err == nil {
		t.Fatal("expected error: missing meta-core dependency")
	}
}

func TestResolveErrorsOnCycle(t *testing.T) {
	root := t.TempDir()
	scaffoldLayers(t, root, map[string]string{
		"a": `apiVersion: fab/v1
kind: Layer
metadata: { name: a, version: 1.0.0 }
spec:
  dependsOn: [{ name: b }]
`,
		"b": `apiVersion: fab/v1
kind: Layer
metadata: { name: b, version: 1.0.0 }
spec:
  dependsOn: [{ name: a }]
`,
	})
	if _, err := (layer.Resolver{Root: root}).Resolve(); err == nil {
		t.Fatal("expected cycle error")
	}
}

func TestComposeMergesObjectTypesAndAspects(t *testing.T) {
	root := t.TempDir()
	scaffoldLayers(t, root, map[string]string{
		"meta-elo": `apiVersion: fab/v1
kind: Layer
metadata: { name: meta-elo, version: 1.0.0 }
spec: {}
`,
		"meta-core": `apiVersion: fab/v1
kind: Layer
metadata: { name: meta-core, version: 1.0.0 }
spec:
  dependsOn: [{ name: meta-elo }]
`,
		"meta-auth": `apiVersion: fab/v1
kind: Layer
metadata: { name: meta-auth, version: 1.0.0 }
spec:
  dependsOn: [{ name: meta-core }]
`,
	})
	// meta-core defines User
	mustWrite(t, filepath.Join(root, "layers/meta-core/schema/objects/user.yaml"), `apiVersion: fab/v1
kind: ObjectType
metadata: { name: User }
spec:
  primaryKey: id
  properties:
    - { name: id, type: string }
    - { name: email, type: string, unique: true }
`)
	// meta-auth attaches an aspect
	mustWrite(t, filepath.Join(root, "layers/meta-auth/schema/aspects/user_auth.yaml"), `apiVersion: fab/v1
kind: Aspect
metadata: { name: UserAuthAspect }
spec:
  extends: { layer: meta-core, type: User }
  properties:
    - { name: last_login, type: timestamp }
`)
	snap, err := (layer.Composer{Root: root}).Compose("acme", "1.0.0")
	if err != nil {
		t.Fatalf("compose: %v", err)
	}
	if len(snap.ObjectTypes) != 1 || snap.ObjectTypes[0].Metadata.Name != "User" {
		t.Errorf("expected merged User; got %+v", snap.ObjectTypes)
	}
	if len(snap.Aspects) != 1 || snap.Aspects[0].Spec.Extends.Type != "User" {
		t.Errorf("expected UserAuthAspect; got %+v", snap.Aspects)
	}
	// Layers list must be in topological order.
	if got := snap.Layers; len(got) != 3 || got[0] != "meta-elo" || got[2] != "meta-auth" {
		t.Errorf("layers order wrong: %v", got)
	}
}

func mustWrite(t *testing.T, p, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}
