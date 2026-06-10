package app_test

import (
	"testing"

	"github.com/fab-oss/foundry/internal/app"
)

// TestEnvContract covers elo_apps.md §5c — the deterministic env injection
// contract per resource type, with names uppercased and dashes turned into
// underscores.
func TestEnvContract(t *testing.T) {
	cases := []struct {
		name      string
		resources map[string]app.Resource
		want      []string
	}{
		{
			name:      "queue",
			resources: map[string]app.Resource{"order-events": {Type: "queue"}},
			want:      []string{"QUEUE_ORDER_EVENTS_URL"},
		},
		{
			name:      "cache",
			resources: map[string]app.Resource{"session-store": {Type: "cache"}},
			want:      []string{"CACHE_SESSION_STORE_URL"},
		},
		{
			name:      "storage emits bucket and region",
			resources: map[string]app.Resource{"uploads": {Type: "storage"}},
			want:      []string{"STORAGE_UPLOADS_BUCKET", "STORAGE_UPLOADS_REGION"},
		},
		{
			name:      "database",
			resources: map[string]app.Resource{"app-db": {Type: "database"}},
			want:      []string{"DATABASE_APP_DB_URL"},
		},
		{
			name:      "secrets",
			resources: map[string]app.Resource{"api-key": {Type: "secrets"}},
			want:      []string{"SECRETS_API_KEY_VALUE"},
		},
		{
			name:      "cdn contributes nothing",
			resources: map[string]app.Resource{"assets": {Type: "cdn"}},
			want:      nil,
		},
		{
			name: "sorted across resources",
			resources: map[string]app.Resource{
				"zeta-queue": {Type: "queue"},
				"alpha-db":   {Type: "database"},
			},
			want: []string{"DATABASE_ALPHA_DB_URL", "QUEUE_ZETA_QUEUE_URL"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := &app.Manifest{
				APIVersion: "fab/v1", Kind: "App",
				Metadata: app.ManifestMeta{Name: "x"},
				Spec:     app.ManifestSpec{Resources: tc.resources},
			}
			got := app.EnvContract(m)
			if len(got) != len(tc.want) {
				t.Fatalf("got %d vars %v, want %d", len(got), got, len(tc.want))
			}
			for i, want := range tc.want {
				if got[i].Name != want {
					t.Errorf("vars[%d] = %s want %s", i, got[i].Name, want)
				}
			}
		})
	}
}

// TestEnvContractIsDeterministic: two calls produce identical output.
func TestEnvContractIsDeterministic(t *testing.T) {
	m := &app.Manifest{
		APIVersion: "fab/v1", Kind: "App",
		Metadata: app.ManifestMeta{Name: "x"},
		Spec: app.ManifestSpec{Resources: map[string]app.Resource{
			"a": {Type: "queue"}, "b": {Type: "storage"}, "c": {Type: "database"},
		}},
	}
	a, b := app.EnvContract(m), app.EnvContract(m)
	if len(a) != len(b) {
		t.Fatalf("lengths differ: %d vs %d", len(a), len(b))
	}
	for i := range a {
		if a[i] != b[i] {
			t.Errorf("entry %d differs: %v vs %v", i, a[i], b[i])
		}
	}
}
