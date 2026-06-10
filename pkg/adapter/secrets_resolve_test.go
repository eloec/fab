package adapter_test

import (
	"strings"
	"testing"

	"github.com/fab-oss/foundry/pkg/adapter"
)

// TestResolveSecretsSchemes covers design rule 4 (elo_adapters.md §11):
// every secret scheme is dereferenced before the adapter constructor runs.
func TestResolveSecretsSchemes(t *testing.T) {
	secrets := adapter.NewMockSecrets(map[string]string{
		"prod/anthropic/api-key": "sk-123",
		"prod/db/url":            "postgres://real",
		"team/token":             "tok",
		"dev/key":                "devkey",
	})
	cases := []struct {
		name string
		in   adapter.Config
		key  string
		want any
	}{
		{"ssm", adapter.Config{"api_key": "ssm://prod/anthropic/api-key"}, "api_key", "sk-123"},
		{"vault", adapter.Config{"dsn": "vault://prod/db/url"}, "dsn", "postgres://real"},
		{"gcp", adapter.Config{"token": "gcp-secrets://team/token"}, "token", "tok"},
		{"local-vault", adapter.Config{"key": "local-vault://dev/key"}, "key", "devkey"},
		{"plain string untouched", adapter.Config{"region": "us-east-1"}, "region", "us-east-1"},
		{"non-string untouched", adapter.Config{"max_tokens": 4096}, "max_tokens", 4096},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := adapter.ResolveSecrets(tc.in, secrets)
			if err != nil {
				t.Fatal(err)
			}
			if out[tc.key] != tc.want {
				t.Errorf("got %v want %v", out[tc.key], tc.want)
			}
		})
	}
}

func TestResolveSecretsNested(t *testing.T) {
	secrets := adapter.NewMockSecrets(map[string]string{"a/b": "deep"})
	in := adapter.Config{
		"outer": map[string]any{
			"inner": "ssm://a/b",
			"list":  []any{"vault://a/b", "plain"},
		},
	}
	out, err := adapter.ResolveSecrets(in, secrets)
	if err != nil {
		t.Fatal(err)
	}
	outer := out["outer"].(map[string]any)
	if outer["inner"] != "deep" {
		t.Errorf("nested map: got %v", outer["inner"])
	}
	list := outer["list"].([]any)
	if list[0] != "deep" || list[1] != "plain" {
		t.Errorf("nested list: got %v", list)
	}
	// Original must not be mutated.
	if in["outer"].(map[string]any)["inner"] != "ssm://a/b" {
		t.Error("ResolveSecrets mutated its input")
	}
}

func TestResolveSecretsErrors(t *testing.T) {
	secrets := adapter.NewMockSecrets(nil)
	if _, err := adapter.ResolveSecrets(adapter.Config{"k": "ssm://missing"}, secrets); err == nil {
		t.Error("missing secret should error")
	}
	if _, err := adapter.ResolveSecrets(adapter.Config{"k": "ssm://x"}, nil); err == nil {
		t.Error("nil secrets facade with a reference should error")
	} else if !strings.Contains(err.Error(), "secrets adapter") {
		t.Errorf("error should explain the fix, got: %v", err)
	}
}

// TestLoadAdapterResolvesBeforeConstruction wires resolution into the Build
// flow: the constructor receives the dereferenced DSN.
func TestLoadAdapterResolvesBeforeConstruction(t *testing.T) {
	secrets := adapter.NewMockSecrets(map[string]string{"prod/db": "postgres://resolved"})
	a, err := adapter.LoadAdapter(adapter.FacadeDatabase, "postgres",
		adapter.Config{"dsn": "ssm://prod/db"}, secrets)
	if err != nil {
		t.Fatal(err)
	}
	db := a.(adapter.DatabaseFacade)
	if db.DSN() != "postgres://resolved" {
		t.Errorf("DSN = %q, want resolved value", db.DSN())
	}
}

func TestLoadAllBuildsSecretsFirst(t *testing.T) {
	reg := adapter.NewRegistry()
	reg.Register(adapter.FacadeSecrets, "mock", func(adapter.Config) (adapter.Adapter, error) {
		return adapter.NewMockSecrets(map[string]string{"k": "v"}), nil
	})
	var got adapter.Config
	reg.Register(adapter.FacadeAI, "probe", func(cfg adapter.Config) (adapter.Adapter, error) {
		got = cfg
		return adapter.NewLocalAI(""), nil
	})
	_, err := reg.LoadAll(map[adapter.Facade]adapter.Selection{
		adapter.FacadeSecrets: {Facade: adapter.FacadeSecrets, Name: "mock"},
		adapter.FacadeAI:      {Facade: adapter.FacadeAI, Name: "probe", Config: adapter.Config{"api_key": "ssm://k"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got["api_key"] != "v" {
		t.Errorf("ai adapter saw %v, want resolved secret", got["api_key"])
	}
}
