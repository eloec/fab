package function

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/fab-oss/foundry/internal/ontology"
)

// This file implements the failure path from elo_functions.md §7: "If a
// function fails (exception, timeout, AI error), the worker retries with
// exponential backoff. After N retries, the failure is recorded in the edit
// store and an alert is emitted via OTEL." The FailureSink stands in for that
// edit-store record + OTEL alert; the orchestrator binds the real exporter.

// RetryPolicy controls the function retry schedule. Zero values fall back to
// five attempts, 100ms base, 30s cap.
type RetryPolicy struct {
	MaxAttempts int
	BaseDelay   time.Duration
	MaxDelay    time.Duration
}

// DefaultRetryPolicy is the schedule used when the caller passes a zero policy.
func DefaultRetryPolicy() RetryPolicy {
	return RetryPolicy{MaxAttempts: 5, BaseDelay: 100 * time.Millisecond, MaxDelay: 30 * time.Second}
}

func (p RetryPolicy) withDefaults() RetryPolicy {
	d := DefaultRetryPolicy()
	if p.MaxAttempts <= 0 {
		p.MaxAttempts = d.MaxAttempts
	}
	if p.BaseDelay <= 0 {
		p.BaseDelay = d.BaseDelay
	}
	if p.MaxDelay <= 0 {
		p.MaxDelay = d.MaxDelay
	}
	return p
}

// Delay returns the backoff before retry number `retry` (0-based): base·2^retry
// capped at MaxDelay.
func (p RetryPolicy) Delay(retry int) time.Duration {
	p = p.withDefaults()
	d := p.BaseDelay
	for i := 0; i < retry; i++ {
		d *= 2
		if d >= p.MaxDelay || d <= 0 {
			return p.MaxDelay
		}
	}
	if d > p.MaxDelay {
		return p.MaxDelay
	}
	return d
}

// Failure records one function whose retries were exhausted.
type Failure struct {
	Function  string
	Trigger   string
	ObjectID  string
	Attempts  int
	LastError string
	At        time.Time
}

// FailureSink receives exhausted function failures.
type FailureSink interface {
	RecordFailure(ctx context.Context, f Failure)
}

// MemoryFailures is the in-memory FailureSink.
type MemoryFailures struct {
	mu       sync.Mutex
	failures []Failure
}

// NewMemoryFailures returns an empty sink.
func NewMemoryFailures() *MemoryFailures { return &MemoryFailures{} }

// RecordFailure implements FailureSink.
func (m *MemoryFailures) RecordFailure(_ context.Context, f Failure) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.failures = append(m.failures, f)
}

// All returns a copy of every recorded failure.
func (m *MemoryFailures) All() []Failure {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Failure(nil), m.failures...)
}

// RunWithRetry executes Run with exponential backoff. After the policy's
// attempts are exhausted, the failure is recorded to sink (if non-nil) and
// the last error is returned.
//
// sleep is injectable for tests; nil means time.Sleep. now is injectable for
// failure timestamps; nil means time.Now.
func RunWithRetry(ctx context.Context, spec *ontology.Function, h Handler, fctx FunctionContext, osdk ScopedOSDK, policy RetryPolicy, sleep func(time.Duration), now func() time.Time, sink FailureSink) (map[string]any, error) {
	policy = policy.withDefaults()
	if sleep == nil {
		sleep = time.Sleep
	}
	if now == nil {
		now = time.Now
	}
	var lastErr error
	for attempt := 0; attempt < policy.MaxAttempts; attempt++ {
		if attempt > 0 {
			sleep(policy.Delay(attempt - 1))
		}
		out, err := Run(ctx, spec, h, fctx, osdk)
		if err == nil {
			return out, nil
		}
		lastErr = err
	}
	if sink != nil {
		sink.RecordFailure(ctx, Failure{
			Function:  spec.Metadata.Name,
			Trigger:   fctx.Trigger,
			ObjectID:  fctx.ObjectID,
			Attempts:  policy.MaxAttempts,
			LastError: lastErr.Error(),
			At:        now(),
		})
	}
	return nil, fmt.Errorf("function %s: %d attempts failed: %w", spec.Metadata.Name, policy.MaxAttempts, lastErr)
}
