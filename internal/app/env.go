package app

import (
	"sort"
	"strings"
)

// EnvVar is one entry in the app's runtime injection contract
// (elo_apps.md §5c). The app reads these standard variables at startup and
// never learns the underlying provider.
type EnvVar struct {
	Name     string // e.g. QUEUE_ORDER_EVENTS_URL
	Resource string // resource name from app.yaml, e.g. order-events
	Type     string // semantic resource type, e.g. queue
}

// EnvContract returns the deterministic list of environment variables the
// deploy step must inject for m's declared resources (elo_apps.md §5c):
//
//	queue    → QUEUE_<NAME>_URL
//	cache    → CACHE_<NAME>_URL
//	storage  → STORAGE_<NAME>_BUCKET + STORAGE_<NAME>_REGION
//	database → DATABASE_<NAME>_URL
//	secrets  → SECRETS_<NAME>_VALUE
//
// Names are uppercased with dashes turned into underscores. The output is
// sorted by resource name then variable name so generators that consume it
// (deployment.yaml env section, secrets.yaml stringData) are reproducible.
func EnvContract(m *Manifest) []EnvVar {
	names := make([]string, 0, len(m.Spec.Resources))
	for name := range m.Spec.Resources {
		names = append(names, name)
	}
	sort.Strings(names)

	var out []EnvVar
	for _, name := range names {
		r := m.Spec.Resources[name]
		upper := EnvName(name)
		add := func(varName string) {
			out = append(out, EnvVar{Name: varName, Resource: name, Type: r.Type})
		}
		switch r.Type {
		case "queue":
			add("QUEUE_" + upper + "_URL")
		case "cache":
			add("CACHE_" + upper + "_URL")
		case "storage":
			add("STORAGE_" + upper + "_BUCKET")
			add("STORAGE_" + upper + "_REGION")
		case "database":
			add("DATABASE_" + upper + "_URL")
		case "secrets":
			add("SECRETS_" + upper + "_VALUE")
		}
	}
	return out
}

// EnvName converts a resource or assembly name to its env-var segment:
// uppercased, dashes → underscores ("order-events" → "ORDER_EVENTS").
func EnvName(name string) string {
	return strings.ToUpper(strings.ReplaceAll(name, "-", "_"))
}
