package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"sync"
	"time"

	"github.com/fab-oss/foundry/internal/ontology"
)

// This file is the streaming pipeline runtime from elo_pipelines.md §7:
// long-running consumers with checkpoint persistence, exactly-once commit
// (rows + checkpoint in one transaction), a dead-letter queue for malformed
// events that never blocks the stream, and backpressure via a bounded channel.

// Event is one record from a stream source. Offset must be monotonically
// increasing within a consumer group; RFC3339 timestamps and zero-padded
// sequence numbers both work because comparison is lexicographic.
type Event struct {
	Offset string
	// Data is the parsed payload. When nil, Raw is parsed as a JSON object;
	// a parse failure dead-letters the event.
	Data map[string]any
	Raw  []byte
}

// StreamSource is the consumer side of a streaming pipeline. Read returns the
// next event or io.EOF when the buffered stream is drained (in-memory and
// replay sources). Ack/commit happens through the checkpoint, not the source.
type StreamSource interface {
	Read(ctx context.Context) (Event, error)
}

// SeekableSource is the optional resume surface: position the source just
// after the given offset. Empty offset means the start of the buffer.
type SeekableSource interface {
	Seek(offset string) error
}

// CheckpointStore persists consumer-group offsets (elo_pipelines.md §7 —
// "checkpoint persistence (in the ontology registry DB)").
type CheckpointStore interface {
	Load(pipeline, group string) (string, error)
	Save(pipeline, group, offset string) error
}

// MemoryCheckpoints is the in-memory CheckpointStore.
type MemoryCheckpoints struct {
	mu      sync.Mutex
	offsets map[string]string
}

// NewMemoryCheckpoints returns an empty store.
func NewMemoryCheckpoints() *MemoryCheckpoints {
	return &MemoryCheckpoints{offsets: map[string]string{}}
}

// Load implements CheckpointStore. A missing checkpoint is "" with no error.
func (m *MemoryCheckpoints) Load(pipeline, group string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.offsets[pipeline+"\x00"+group], nil
}

// Save implements CheckpointStore.
func (m *MemoryCheckpoints) Save(pipeline, group, offset string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.offsets[pipeline+"\x00"+group] = offset
	return nil
}

// TxnSink commits a batch of rows together with the checkpoint — the
// exactly-once contract (§7: "exactly-once delivery via two-phase commit").
// Either both land or neither does.
type TxnSink interface {
	CommitBatch(ctx context.Context, objectType string, rows []map[string]any, pipeline, group, offset string) error
}

// MemoryTxnSink pairs a MemorySink with a CheckpointStore under one lock —
// the in-memory stand-in for a transactional store.
type MemoryTxnSink struct {
	Sink        *MemorySink
	Checkpoints CheckpointStore

	mu sync.Mutex
	// FailFirst makes the first N commits fail — for crash/retry tests.
	FailFirst int
	commits   int
}

// CommitBatch implements TxnSink.
func (s *MemoryTxnSink) CommitBatch(ctx context.Context, objectType string, rows []map[string]any, pipeline, group, offset string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.commits++
	if s.commits <= s.FailFirst {
		return fmt.Errorf("txn sink: simulated commit failure %d", s.commits)
	}
	for _, row := range rows {
		if err := s.Sink.Upsert(ctx, objectType, row); err != nil {
			return err
		}
	}
	return s.Checkpoints.Save(pipeline, group, offset)
}

// StreamDeadLetter records one malformed event (§7 — "dead-letter queue for
// malformed events"; design rule 7: they never block the stream).
type StreamDeadLetter struct {
	Pipeline string
	Group    string
	Offset   string
	Raw      []byte
	Error    string
	At       time.Time
}

// DeadLetterQueue receives malformed stream events.
type DeadLetterQueue interface {
	Record(d StreamDeadLetter)
}

// MemoryDLQ is the in-memory DeadLetterQueue.
type MemoryDLQ struct {
	mu      sync.Mutex
	entries []StreamDeadLetter
}

// NewMemoryDLQ returns an empty queue.
func NewMemoryDLQ() *MemoryDLQ { return &MemoryDLQ{} }

// Record implements DeadLetterQueue.
func (m *MemoryDLQ) Record(d StreamDeadLetter) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.entries = append(m.entries, d)
}

// Entries returns a copy of every dead letter.
func (m *MemoryDLQ) Entries() []StreamDeadLetter {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]StreamDeadLetter(nil), m.entries...)
}

// MemoryStream is the channel-style in-memory StreamSource for tests and CLI
// replays. It keeps the full buffered history so a consumer can Seek back.
type MemoryStream struct {
	mu     sync.Mutex
	events []Event
	pos    int
}

// NewMemoryStream returns a stream pre-loaded with events (sorted by offset).
func NewMemoryStream(events ...Event) *MemoryStream {
	s := &MemoryStream{events: append([]Event(nil), events...)}
	sort.SliceStable(s.events, func(i, j int) bool { return s.events[i].Offset < s.events[j].Offset })
	return s
}

// Append adds an event to the buffer.
func (s *MemoryStream) Append(e Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, e)
}

// Read implements StreamSource; io.EOF when the buffer is drained.
func (s *MemoryStream) Read(_ context.Context) (Event, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pos >= len(s.events) {
		return Event{}, io.EOF
	}
	e := s.events[s.pos]
	s.pos++
	return e, nil
}

// Seek implements SeekableSource: position just after offset.
func (s *MemoryStream) Seek(offset string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pos = 0
	for s.pos < len(s.events) && s.events[s.pos].Offset <= offset {
		s.pos++
	}
	return nil
}

// DefaultStreamBatch is the commit batch size when Runner.BatchSize is 0.
const DefaultStreamBatch = 100

// DefaultStreamBuffer is the bounded-channel size when Runner.Buffer is 0 —
// the backpressure bound from §7: when the object store cannot keep up, the
// reader goroutine blocks and the source stops being consumed.
const DefaultStreamBuffer = 256

// Runner consumes one streaming pipeline (elo_pipelines.md §7).
type Runner struct {
	Pipeline    *ontology.Pipeline
	Source      StreamSource
	Sink        TxnSink
	Checkpoints CheckpointStore
	DeadLetters DeadLetterQueue
	// Group overrides the consumer group; default is the pipeline's
	// trigger.streaming.consumer_group, falling back to "default".
	Group     string
	BatchSize int
	Buffer    int
	// Edit-policy hooks — same contract as Engine.
	EditPolicyForProperty func(objectType, property string) ontology.EditPolicy
	EditsForObject        func(ctx context.Context, objectType, id string) ([]ontology.EditEntry, error)
}

// Run consumes the stream until it is drained (io.EOF) or ctx is cancelled.
//
// Flow per §7: load checkpoint → seek → read through a bounded channel
// (backpressure) → map + edit-merge each event (malformed → DLQ, never
// blocking) → CommitBatch writes rows and checkpoint together (exactly-once).
func (r *Runner) Run(ctx context.Context) (Result, error) {
	if r.Pipeline == nil {
		return Result{}, fmt.Errorf("pipeline: nil pipeline")
	}
	if r.Source == nil || r.Sink == nil || r.Checkpoints == nil {
		return Result{}, fmt.Errorf("pipeline %s: source, sink, and checkpoints are required", r.Pipeline.Metadata.Name)
	}
	name := r.Pipeline.Metadata.Name
	group := r.group()
	res := Result{Pipeline: name, StartedAt: time.Now()}

	offset, err := r.Checkpoints.Load(name, group)
	if err != nil {
		return res, fmt.Errorf("load checkpoint: %w", err)
	}
	if s, ok := r.Source.(SeekableSource); ok && offset != "" {
		if err := s.Seek(offset); err != nil {
			return res, fmt.Errorf("seek to checkpoint %q: %w", offset, err)
		}
	}

	// Bounded channel between the reader goroutine and the commit loop. When
	// commits are slow the channel fills and the reader blocks — backpressure
	// reaches the source instead of growing memory.
	buffer := r.Buffer
	if buffer <= 0 {
		buffer = DefaultStreamBuffer
	}
	events := make(chan Event, buffer)
	readErr := make(chan error, 1)
	rctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		defer close(events)
		for {
			ev, err := r.Source.Read(rctx)
			if err != nil {
				if !errors.Is(err, io.EOF) && !errors.Is(err, context.Canceled) {
					readErr <- err
				}
				return
			}
			select {
			case events <- ev:
			case <-rctx.Done():
				return
			}
		}
	}()

	batchSize := r.BatchSize
	if batchSize <= 0 {
		batchSize = DefaultStreamBatch
	}
	objectType := r.Pipeline.Spec.Target.ObjectType
	for {
		batch := nextBatch(ctx, events, batchSize)
		if len(batch) == 0 {
			break
		}
		rows := make([]map[string]any, 0, len(batch))
		for _, ev := range batch {
			res.Fetched++
			row, err := r.decodeEvent(ev)
			if err != nil {
				res.Errors++
				if r.DeadLetters != nil {
					r.DeadLetters.Record(StreamDeadLetter{
						Pipeline: name, Group: group, Offset: ev.Offset,
						Raw: ev.Raw, Error: err.Error(), At: time.Now(),
					})
				}
				continue // design rule 7: malformed events never block the stream
			}
			merged, conflicts := r.merge(ctx, objectType, row)
			res.Conflicts += conflicts
			rows = append(rows, merged)
		}
		lastOffset := batch[len(batch)-1].Offset
		// Commit even when every row dead-lettered: the checkpoint must move
		// past poison events or restart would replay them forever.
		if err := r.Sink.CommitBatch(ctx, objectType, rows, name, group, lastOffset); err != nil {
			res.DurationMS = time.Since(res.StartedAt).Milliseconds()
			return res, fmt.Errorf("commit batch at offset %s: %w", lastOffset, err)
		}
		res.Upserted += len(rows)
	}

	select {
	case err := <-readErr:
		res.DurationMS = time.Since(res.StartedAt).Milliseconds()
		return res, fmt.Errorf("stream read: %w", err)
	default:
	}
	res.DurationMS = time.Since(res.StartedAt).Milliseconds()
	return res, ctx.Err()
}

func (r *Runner) group() string {
	if r.Group != "" {
		return r.Group
	}
	if s := r.Pipeline.Spec.Trigger.Streaming; s != nil && s.ConsumerGroup != "" {
		return s.ConsumerGroup
	}
	return "default"
}

// decodeEvent yields the mapped row for one event, parsing Raw when Data is
// absent.
func (r *Runner) decodeEvent(ev Event) (map[string]any, error) {
	data := ev.Data
	if data == nil {
		if err := json.Unmarshal(ev.Raw, &data); err != nil {
			return nil, fmt.Errorf("malformed event: %w", err)
		}
	}
	return applyMapping(r.Pipeline.Spec.Target.Mapping, data)
}

func (r *Runner) merge(ctx context.Context, objectType string, row map[string]any) (map[string]any, int) {
	e := Engine{EditPolicyForProperty: r.EditPolicyForProperty, EditsForObject: r.EditsForObject}
	return e.merge(ctx, objectType, row)
}

// nextBatch blocks for the first event, then drains whatever is immediately
// available up to max. Returns nil when the channel is closed.
func nextBatch(ctx context.Context, events <-chan Event, max int) []Event {
	var batch []Event
	select {
	case ev, ok := <-events:
		if !ok {
			return nil
		}
		batch = append(batch, ev)
	case <-ctx.Done():
		return nil
	}
	for len(batch) < max {
		select {
		case ev, ok := <-events:
			if !ok {
				return batch
			}
			batch = append(batch, ev)
		default:
			return batch
		}
	}
	return batch
}
