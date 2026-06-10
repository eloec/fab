package adapter

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// EnvSecrets resolves secret refs from process environment variables. This is
// the deliberate exception to "adapters never read env vars" (elo_adapters.md
// §11 rule 3): the environment IS this provider's backend, the same way SSM
// is ssm's. Refs map to variable names; "/" becomes "_" and the name is
// upper-cased so "prod/anthropic/api-key" reads PROD_ANTHROPIC_API_KEY.
type EnvSecrets struct {
	prefix string
}

// NewEnvSecrets returns an EnvSecrets with the optional variable prefix.
func NewEnvSecrets(prefix string) *EnvSecrets { return &EnvSecrets{prefix: prefix} }

// Facade returns FacadeSecrets.
func (*EnvSecrets) Facade() Facade { return FacadeSecrets }

// Name returns "env".
func (*EnvSecrets) Name() string { return "env" }

// GetSecret reads the variable derived from ref.
func (e *EnvSecrets) GetSecret(_ context.Context, ref string) (string, error) {
	name := e.varName(ref)
	v, ok := os.LookupEnv(name)
	if !ok || v == "" {
		return "", fmt.Errorf("env-secrets: %s is not set (ref %q)", name, ref)
	}
	return v, nil
}

// SetSecret is rejected — the environment is read-only at runtime. Use the
// deployment platform to set variables.
func (e *EnvSecrets) SetSecret(_ context.Context, ref, _ string) error {
	return fmt.Errorf("env-secrets: refusing to write %q — environment variables are managed by the platform, not at runtime", ref)
}

func (e *EnvSecrets) varName(ref string) string {
	s := strings.NewReplacer("/", "_", "-", "_", ".", "_").Replace(ref)
	return e.prefix + strings.ToUpper(s)
}

// FileSecrets stores secrets in a flat JSON file ({"ref": "value"}). It backs
// the "file" adapter and the "local-vault" adapter mandated by FC2
// (elo_philosophy.md): dev uses the same secret-injection path as prod, only
// the backend differs.
type FileSecrets struct {
	mu   sync.Mutex
	path string
}

// NewFileSecrets returns a FileSecrets reading and writing path.
func NewFileSecrets(path string) (*FileSecrets, error) {
	if path == "" {
		return nil, fmt.Errorf("file-secrets: %q is required but not set", "path")
	}
	return &FileSecrets{path: path}, nil
}

// Facade returns FacadeSecrets.
func (*FileSecrets) Facade() Facade { return FacadeSecrets }

// Name returns "file".
func (*FileSecrets) Name() string { return "file" }

// GetSecret reads ref from the JSON file.
func (f *FileSecrets) GetSecret(_ context.Context, ref string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	store, err := f.load()
	if err != nil {
		return "", err
	}
	v, ok := store[ref]
	if !ok {
		return "", fmt.Errorf("file-secrets: no value for %q in %s", ref, f.path)
	}
	return v, nil
}

// SetSecret writes ref → value and persists the file with 0600 permissions.
func (f *FileSecrets) SetSecret(_ context.Context, ref, value string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	store, err := f.load()
	if err != nil {
		return err
	}
	store[ref] = value
	b, err := json.MarshalIndent(store, "", "  ")
	if err != nil {
		return fmt.Errorf("file-secrets: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(f.path), 0o755); err != nil {
		return fmt.Errorf("file-secrets: %w", err)
	}
	return os.WriteFile(f.path, b, 0o600)
}

// load reads the JSON store; a missing file is an empty store.
func (f *FileSecrets) load() (map[string]string, error) {
	store := map[string]string{}
	b, err := os.ReadFile(f.path)
	if os.IsNotExist(err) {
		return store, nil
	}
	if err != nil {
		return nil, fmt.Errorf("file-secrets: %w", err)
	}
	if err := json.Unmarshal(b, &store); err != nil {
		return nil, fmt.Errorf("file-secrets: parse %s: %w", f.path, err)
	}
	return store, nil
}

func init() {
	Default().Register(FacadeSecrets, "env", func(cfg Config) (Adapter, error) {
		return NewEnvSecrets(cfg.Get("prefix", "")), nil
	})
	Default().Register(FacadeSecrets, "file", func(cfg Config) (Adapter, error) {
		path, err := cfg.Require("path")
		if err != nil {
			return nil, err
		}
		return NewFileSecrets(path)
	})
	// local-vault is the scaffold default from foundry.Default (elo_init.md):
	// a FileSecrets at .fab/secrets.json unless configured otherwise.
	Default().Register(FacadeSecrets, "local-vault", func(cfg Config) (Adapter, error) {
		return NewFileSecrets(cfg.Get("path", filepath.Join(".fab", "secrets.json")))
	})
}
