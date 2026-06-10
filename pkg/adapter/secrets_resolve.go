package adapter

import (
	"context"
	"fmt"
	"strings"
)

// secretSchemes are the reference prefixes the runtime dereferences before an
// adapter constructor runs (elo_adapters.md §7 and §11 rule 4: "secrets are
// resolved before injection — adapters never call the secrets adapter
// directly").
var secretSchemes = []string{"ssm://", "vault://", "gcp-secrets://", "local-vault://"}

// isSecretRef reports whether s carries one of the secret schemes and returns
// the path part.
func isSecretRef(s string) (string, bool) {
	for _, scheme := range secretSchemes {
		if strings.HasPrefix(s, scheme) {
			return strings.TrimPrefix(s, scheme), true
		}
	}
	return "", false
}

// ResolveSecrets returns a copy of cfg with every secret reference replaced
// by the value from secrets. References may appear at any nesting depth
// (maps and lists). The input Config is never mutated.
//
// A reference with a nil secrets facade is a configuration error — the caller
// must build the secrets adapter first (see LoadAdapter).
func ResolveSecrets(cfg Config, secrets SecretsFacade) (Config, error) {
	if cfg == nil {
		return nil, nil
	}
	out, err := resolveValue(map[string]any(cfg), secrets)
	if err != nil {
		return nil, err
	}
	return Config(out.(map[string]any)), nil
}

func resolveValue(v any, secrets SecretsFacade) (any, error) {
	switch t := v.(type) {
	case string:
		path, ok := isSecretRef(t)
		if !ok {
			return t, nil
		}
		if secrets == nil {
			return nil, fmt.Errorf("adapter config: %q is a secret reference but no secrets adapter is configured (set adapters.secrets in foundry.yaml)", t)
		}
		resolved, err := secrets.GetSecret(context.Background(), path)
		if err != nil {
			return nil, fmt.Errorf("resolve secret %q: %w", t, err)
		}
		return resolved, nil
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, inner := range t {
			r, err := resolveValue(inner, secrets)
			if err != nil {
				return nil, err
			}
			out[k] = r
		}
		return out, nil
	case []any:
		out := make([]any, len(t))
		for i, inner := range t {
			r, err := resolveValue(inner, secrets)
			if err != nil {
				return nil, err
			}
			out[i] = r
		}
		return out, nil
	default:
		return v, nil
	}
}

// Load builds the adapter for (facade, name) after resolving secret
// references in cfg via secrets. This is the runtime injection path: the
// constructor only ever sees dereferenced values (design rule 4).
func (r *Registry) Load(facade Facade, name string, cfg Config, secrets SecretsFacade) (Adapter, error) {
	resolved, err := ResolveSecrets(cfg, secrets)
	if err != nil {
		return nil, fmt.Errorf("adapter %s/%s: %w", facade, name, err)
	}
	return r.Build(facade, name, resolved)
}

// LoadAdapter is Load on the Default registry.
func LoadAdapter(facade Facade, name string, cfg Config, secrets SecretsFacade) (Adapter, error) {
	return Default().Load(facade, name, cfg, secrets)
}

// LoadAll constructs every adapter in selection. The secrets facade is built
// first (its own config must not contain secret references — there is nothing
// to resolve them with yet), then injected into every other constructor.
func (r *Registry) LoadAll(selection map[Facade]Selection) (map[Facade]Adapter, error) {
	out := map[Facade]Adapter{}
	var secrets SecretsFacade
	if sel, ok := selection[FacadeSecrets]; ok {
		a, err := r.Build(FacadeSecrets, sel.Name, sel.Config)
		if err != nil {
			return nil, fmt.Errorf("adapter secrets/%s: %w", sel.Name, err)
		}
		var isSecrets bool
		secrets, isSecrets = a.(SecretsFacade)
		if !isSecrets {
			return nil, fmt.Errorf("adapter secrets/%s does not satisfy SecretsFacade", sel.Name)
		}
		out[FacadeSecrets] = a
	}
	for facade, sel := range selection {
		if facade == FacadeSecrets {
			continue
		}
		a, err := r.Load(facade, sel.Name, sel.Config, secrets)
		if err != nil {
			return nil, err
		}
		out[facade] = a
	}
	return out, nil
}
