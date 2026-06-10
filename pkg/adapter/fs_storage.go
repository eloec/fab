package adapter

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// FSStorage is the local-filesystem StorageFacade implementation, rooted at
// the configured directory. It is the stdlib-only counterpart to s3/gcs/minio
// (elo_adapters.md §2) and the natural choice for dev environments.
type FSStorage struct {
	root string
}

// NewFSStorage returns an FSStorage rooted at root. The directory is created
// on first Put; construction never touches the disk.
func NewFSStorage(root string) (*FSStorage, error) {
	if root == "" {
		return nil, fmt.Errorf("fs-storage: %q is required but not set", "root")
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("fs-storage: resolve root: %w", err)
	}
	return &FSStorage{root: abs}, nil
}

// Facade returns FacadeStorage.
func (*FSStorage) Facade() Facade { return FacadeStorage }

// Name returns "fs".
func (*FSStorage) Name() string { return "fs" }

// path maps key to an on-disk path, rejecting traversal outside the root.
func (s *FSStorage) path(key string) (string, error) {
	if key == "" {
		return "", fmt.Errorf("fs-storage: empty key")
	}
	clean := filepath.Clean(filepath.FromSlash(key))
	if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) || filepath.IsAbs(clean) {
		return "", fmt.Errorf("fs-storage: key %q escapes the storage root", key)
	}
	return filepath.Join(s.root, clean), nil
}

// Put writes body under key, creating parent directories as needed. The
// contentType is not persisted — local files carry type by extension.
func (s *FSStorage) Put(_ context.Context, key string, body []byte, _ string) (string, error) {
	p, err := s.path(key)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return "", fmt.Errorf("fs-storage: %w", err)
	}
	if err := os.WriteFile(p, body, 0o644); err != nil {
		return "", fmt.Errorf("fs-storage: %w", err)
	}
	return key, nil
}

// Get reads the object stored under key.
func (s *FSStorage) Get(_ context.Context, key string) ([]byte, error) {
	p, err := s.path(key)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, fmt.Errorf("fs-storage: %w", err)
	}
	return b, nil
}

// Delete removes the object. Deleting an absent key is not an error — that
// matches s3 semantics so swapping providers does not change behaviour.
func (s *FSStorage) Delete(_ context.Context, key string) error {
	p, err := s.path(key)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("fs-storage: %w", err)
	}
	return nil
}

// URL returns a file:// URL. TTL has no meaning locally and is ignored.
func (s *FSStorage) URL(_ context.Context, key string, _ int) (string, error) {
	p, err := s.path(key)
	if err != nil {
		return "", err
	}
	return "file://" + filepath.ToSlash(p), nil
}

func init() {
	Default().Register(FacadeStorage, "fs", func(cfg Config) (Adapter, error) {
		root, err := cfg.Require("root")
		if err != nil {
			return nil, err
		}
		return NewFSStorage(root)
	})
}
