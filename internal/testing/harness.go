// Package testing contains the test harnesses described in
// .claude/plans/genesis/elo_testing.md.
//
// elo_testing.md §3-§5 calls out three primary harnesses every layer
// developer needs:
//
//   - MockOSDK         — service unit tests (§3).
//   - HookHarness      — hook unit tests (§5).
//   - FunctionHarness  — function unit tests (§4) with declared-output validation.
//
// All harnesses are fast (millisecond), have no external deps, and exercise
// the same contracts the production runtime enforces. That keeps the unit
// suite the fastest place to catch regressions; integration suites only catch
// what the harnesses can't (real provider behaviour).
package testing

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/fab-oss/foundry/internal/function"
	"github.com/fab-oss/foundry/internal/hook"
	"github.com/fab-oss/foundry/internal/ontology"
)

// MockOSDK is the in-memory OSDK service unit tests use (elo_testing.md §3).
//
// Seed data via ObjectStore.Seed; every read returns the seeded snapshot;
// every write is recorded so tests can assert on side effects.
type MockOSDK struct {
	mu      sync.Mutex
	objects map[string]map[string]map[string]any // type → id → row
	writes  []WriteRecord
}

// WriteRecord captures one write. Tests assert on this slice.
type WriteRecord struct {
	ObjectType string
	ID         string
	Patch      map[string]any
}

// NewMockOSDK returns an empty MockOSDK.
func NewMockOSDK() *MockOSDK {
	return &MockOSDK{objects: map[string]map[string]map[string]any{}}
}

// Seed inserts rows for objectType. Replaces any prior rows for that type.
func (m *MockOSDK) Seed(objectType string, rows []map[string]any) {
	m.mu.Lock()
	defer m.mu.Unlock()
	bucket := map[string]map[string]any{}
	for _, r := range rows {
		id, _ := r["id"].(string)
		bucket[id] = r
	}
	m.objects[objectType] = bucket
}

// Get returns one row.
func (m *MockOSDK) Get(_ context.Context, objectType, id string) (map[string]any, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	bucket, ok := m.objects[objectType]
	if !ok {
		return nil, fmt.Errorf("mock-osdk: type %q not seeded", objectType)
	}
	r, ok := bucket[id]
	if !ok {
		return nil, errors.New("not-found")
	}
	cp := make(map[string]any, len(r))
	for k, v := range r {
		cp[k] = v
	}
	return cp, nil
}

// Filter returns rows matching every key=value pair in match. The match
// language is intentionally narrow — service tests should mirror the
// generated OSDK's typed filter, not rebuild a query DSL.
func (m *MockOSDK) Filter(_ context.Context, objectType string, match map[string]any) ([]map[string]any, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	bucket := m.objects[objectType]
	var out []map[string]any
	for _, r := range bucket {
		if matches(r, match) {
			cp := make(map[string]any, len(r))
			for k, v := range r {
				cp[k] = v
			}
			out = append(out, cp)
		}
	}
	return out, nil
}

// Update applies patch to the row at (objectType, id) and records it.
func (m *MockOSDK) Update(_ context.Context, objectType, id string, patch map[string]any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	bucket, ok := m.objects[objectType]
	if !ok {
		bucket = map[string]map[string]any{}
		m.objects[objectType] = bucket
	}
	row, ok := bucket[id]
	if !ok {
		row = map[string]any{"id": id}
		bucket[id] = row
	}
	for k, v := range patch {
		row[k] = v
	}
	m.writes = append(m.writes, WriteRecord{ObjectType: objectType, ID: id, Patch: patch})
	return nil
}

// Create inserts a new row and returns its id.
func (m *MockOSDK) Create(_ context.Context, objectType string, row map[string]any) (string, error) {
	id, _ := row["id"].(string)
	if id == "" {
		id = fmt.Sprintf("mock-%s-%d", objectType, len(m.objects[objectType])+1)
		row["id"] = id
	}
	_ = m.Update(context.Background(), objectType, id, row)
	return id, nil
}

// Writes returns every recorded write.
func (m *MockOSDK) Writes() []WriteRecord {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]WriteRecord, len(m.writes))
	copy(out, m.writes)
	return out
}

func matches(row, q map[string]any) bool {
	for k, v := range q {
		if row[k] != v {
			return false
		}
	}
	return true
}

// HookHarness drives one hook handler in isolation.
//
// The harness builds a context matching the hook type and runs the handler.
// Tests assert on the returned error (Abort vs internal) and on side effects
// recorded by the injected MockOSDK.
type HookHarness struct {
	Type    hook.HookType
	OSDK    *MockOSDK
	Handler any // PreActionHandler | PostActionHandler | ObjectUpdatedHandler | EventHandler
}

// PreActionContext returns a fresh PreActionContext using the harness's
// MockOSDK as the read-only OSDK.
func (h HookHarness) PreActionContext(params map[string]any) hook.PreActionContext {
	return hook.PreActionContext{ActionParams: params, OSDK: h.OSDK}
}

// RunPreAction invokes the handler. h.Handler must be a hook.PreActionHandler.
func (h HookHarness) RunPreAction(ctx context.Context, params map[string]any) error {
	handler, ok := h.Handler.(hook.PreActionHandler)
	if !ok {
		return fmt.Errorf("harness handler is not a PreActionHandler")
	}
	return handler(ctx, h.PreActionContext(params))
}

// FunctionHarness drives one function handler in isolation.
//
// elo_functions.md §9 requires every test to validate that the function's
// returned dict matches the declared output property names. AssertOutputComplete
// checks that every declared write key appears.
type FunctionHarness struct {
	Spec    *ontology.Function
	Handler function.Handler
	OSDK    *MockOSDK
}

// Run executes the function and validates its output against Spec.
func (h FunctionHarness) Run(ctx context.Context, fctx function.FunctionContext) (map[string]any, error) {
	osdk := scopedFromMock(h.OSDK)
	out, err := function.Run(ctx, h.Spec, h.Handler, fctx, osdk)
	if err != nil {
		return nil, err
	}
	if err := h.AssertOutputComplete(out); err != nil {
		return out, err
	}
	return out, nil
}

// AssertOutputComplete checks that out contains every declared write key.
func (h FunctionHarness) AssertOutputComplete(out map[string]any) error {
	for _, w := range h.Spec.Spec.Output.Writes {
		if _, ok := out[w.Property]; !ok {
			return fmt.Errorf("function %s: output missing declared property %q", h.Spec.Metadata.Name, w.Property)
		}
	}
	return nil
}

// scopedFromMock adapts MockOSDK to function.ScopedOSDK. We accept the cast
// here so tests can pass a single MockOSDK across hook + function harnesses.
type mockScopedOSDK struct{ *MockOSDK }

func scopedFromMock(m *MockOSDK) function.ScopedOSDK { return mockScopedOSDK{m} }

func (m mockScopedOSDK) GetViaLink(ctx context.Context, _, _, _ string) (map[string]any, error) {
	return nil, errors.New("MockOSDK.GetViaLink: link traversal not modelled in unit tests")
}
