// Package store is the ELO object store runtime: the data plane of
// elo_ontology.md §6. One logical table per object type (A3), a per-type edit
// store (§14), an audit log (§17), typed links, and the ObjectSet query
// engine (§2, elo_oag.md §8).
//
// MemStore is the in-process implementation that ships with the CLI — it
// backs local development, tests, and the generated OSDK's default runtime.
// The storage backend sits behind this package's interfaces so a PostgreSQL
// implementation can replace it without touching apps or schema
// (elo_ontology.md §18 — storage backend abstraction).
package store

import (
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/fab-oss/foundry/internal/ontology"
)

// Row is one object instance's property map.
type Row map[string]any

// Actor is the authenticated identity a read or write runs as. Attrs carries
// scope attributes referenced by row filters and isolation keys
// (actor.fleet_id, actor.org_id — elo_ontology.md §17).
type Actor struct {
	ID    string
	Roles []string
	Attrs map[string]any
}

// System is the privileged actor used by pipelines and the framework itself.
// It bypasses access policies — pipelines run inside the trust boundary.
var System = Actor{ID: "system", Roles: []string{"system"}}

// WriteSource distinguishes the three writers of elo_ontology.md §14:
// pipelines write the base table; users (actions, direct OSDK writes) and
// functions write the edit store.
type WriteSource int

const (
	SourcePipeline WriteSource = iota
	SourceUser
	SourceFunction
)

// Event is emitted after a committed write. The function worker and the
// Index Funnel (elo_oag.md §9) subscribe to these.
type Event struct {
	ObjectType string
	ObjectID   string
	Changed    map[string]any // property → new value
	Source     WriteSource
	Actor      string
	Deleted    bool
	At         time.Time
}

// AuditEntry is one row of the automatic audit trail (elo_ontology.md §17).
type AuditEntry struct {
	ObjectType string    `json:"object_type"`
	ObjectID   string    `json:"object_id"`
	Operation  string    `json:"operation"` // write | action | delete | revert
	ActorID    string    `json:"actor_id"`
	ActorRoles []string  `json:"actor_roles"`
	Property   string    `json:"property,omitempty"`
	OldValue   any       `json:"old_value,omitempty"`
	NewValue   any       `json:"new_value,omitempty"`
	ActionName string    `json:"action_name,omitempty"`
	Timestamp  time.Time `json:"timestamp"`
}

// VectorMeta is the bookkeeping the embedding Function stamps next to each
// vector (elo_oag.md §4 — model, model_version, content_hash, embedded_at).
type VectorMeta struct {
	Model        string
	ModelVersion string
	ContentHash  string
	EmbeddedAt   time.Time
}

// MemStore is the in-memory object store. Safe for concurrent use.
type MemStore struct {
	mu       sync.RWMutex
	snapshot *ontology.Snapshot

	tables map[string]map[string]Row                             // type → id → base row
	edits  map[string]map[string]map[string][]ontology.EditEntry // type → id → property → history
	links  map[string]map[string][]string                        // link name → source id → target ids

	vectors map[string]map[string]map[string][]float32 // type → id → property → vector
	vmeta   map[string]map[string]map[string]VectorMeta

	audit []AuditEntry

	observers []func(Event)
	buffering bool    // a Tx commit is in flight — hold events
	buffered  []Event // events held until the Tx commits

	lexical LexicalIndex
	vector  VectorIndex

	clock func() time.Time
}

// NewMemStore builds a store for one ontology snapshot. The snapshot supplies
// the schema: property edit policies, link definitions, access policies, and
// cascade semantics.
func NewMemStore(snap *ontology.Snapshot) *MemStore {
	s := &MemStore{
		snapshot: snap,
		tables:   map[string]map[string]Row{},
		edits:    map[string]map[string]map[string][]ontology.EditEntry{},
		links:    map[string]map[string][]string{},
		vectors:  map[string]map[string]map[string][]float32{},
		vmeta:    map[string]map[string]map[string]VectorMeta{},
		clock:    func() time.Time { return time.Now().UTC() },
	}
	s.lexical = naiveLexical{s}
	s.vector = exactVector{s}
	return s
}

// SetClock injects a deterministic clock for tests.
func (s *MemStore) SetClock(f func() time.Time) { s.clock = f }

// Snapshot returns the schema snapshot the store was built from.
func (s *MemStore) Snapshot() *ontology.Snapshot { return s.snapshot }

// Subscribe registers an observer for committed write events. Observers run
// synchronously after commit, outside the store lock.
func (s *MemStore) Subscribe(f func(Event)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.observers = append(s.observers, f)
}

// SetIndexes swaps the lexical and vector index implementations. The Index
// Funnel (elo_oag.md §9) installs its maintained indexes here; the defaults
// scan exactly.
func (s *MemStore) SetIndexes(lex LexicalIndex, vec VectorIndex) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if lex != nil {
		s.lexical = lex
	}
	if vec != nil {
		s.vector = vec
	}
}

func (s *MemStore) objectType(name string) (*ontology.ObjectType, error) {
	if t := s.snapshot.FindObjectType(name); t != nil {
		return t, nil
	}
	return nil, fmt.Errorf("store: unknown object type %q", name)
}

// mergedProperties returns the type's own properties plus every aspect's
// properties (P4 — the merged type the OSDK sees).
func (s *MemStore) mergedProperties(t *ontology.ObjectType) []ontology.Property {
	props := append([]ontology.Property(nil), t.Spec.Properties...)
	for _, a := range s.snapshot.Aspects {
		if a.Spec.Extends.Type == t.Metadata.Name {
			props = append(props, a.Spec.Properties...)
		}
	}
	return props
}

func (s *MemStore) editPolicy(t *ontology.ObjectType, property string) ontology.EditPolicy {
	for _, p := range s.mergedProperties(t) {
		if p.Name == property {
			if p.IsVector() {
				// A vector property is function-owned whether or not it is
				// written down (elo_oag.md §4).
				return ontology.EditPolicyFunctionWins
			}
			if p.EditPolicy != "" {
				return ontology.EditPolicy(p.EditPolicy)
			}
		}
	}
	return ontology.EditPolicyPipelineWins
}

// Upsert writes one object. Pipeline writes land in the base table; user and
// function writes land in the edit store (elo_ontology.md §14). The write is
// audited and an Event is emitted post-commit.
func (s *MemStore) Upsert(objType, id string, values Row, source WriteSource, actor Actor) error {
	t, err := s.objectType(objType)
	if err != nil {
		return err
	}
	if err := s.checkWrite(t, actor, source); err != nil {
		return err
	}

	s.mu.Lock()
	if s.tables[objType] == nil {
		s.tables[objType] = map[string]Row{}
	}
	base := s.tables[objType][id]
	if base == nil {
		base = Row{}
		if t.Spec.PrimaryKey != "" {
			base[t.Spec.PrimaryKey] = id
		}
		s.tables[objType][id] = base
	}
	changed := map[string]any{}
	now := s.clock()
	for prop, v := range values {
		policy := s.editPolicy(t, prop)
		switch source {
		case SourcePipeline:
			if policy == ontology.EditPolicyUserOnly {
				continue // pipeline never writes user_only properties
			}
			old := base[prop]
			if !equalValue(old, v) {
				changed[prop] = v
				s.appendAudit(AuditEntry{ObjectType: objType, ObjectID: id, Operation: "write",
					ActorID: actor.ID, ActorRoles: actor.Roles, Property: prop,
					OldValue: old, NewValue: v, Timestamp: now})
			}
			base[prop] = v
		case SourceUser, SourceFunction:
			editedBy := "user:" + actor.ID
			if source == SourceFunction {
				editedBy = "function:" + actor.ID
			}
			old := s.currentValueLocked(t, objType, id, prop)
			if s.edits[objType] == nil {
				s.edits[objType] = map[string]map[string][]ontology.EditEntry{}
			}
			if s.edits[objType][id] == nil {
				s.edits[objType][id] = map[string][]ontology.EditEntry{}
			}
			s.edits[objType][id][prop] = append(s.edits[objType][id][prop], ontology.EditEntry{
				ObjectID: id, Property: prop, Value: v, EditedBy: editedBy, EditedAt: now,
			})
			if !equalValue(old, v) {
				changed[prop] = v
			}
			s.appendAudit(AuditEntry{ObjectType: objType, ObjectID: id, Operation: "write",
				ActorID: actor.ID, ActorRoles: actor.Roles, Property: prop,
				OldValue: old, NewValue: v, Timestamp: now})
		}
	}
	observers := append([]func(Event){}, s.observers...)
	buffering := s.buffering
	if buffering && len(changed) > 0 {
		s.buffered = append(s.buffered, Event{ObjectType: objType, ObjectID: id, Changed: changed, Source: source, Actor: actor.ID, At: now})
	}
	s.mu.Unlock()

	if !buffering && len(changed) > 0 {
		ev := Event{ObjectType: objType, ObjectID: id, Changed: changed, Source: source, Actor: actor.ID, At: now}
		for _, o := range observers {
			o(ev)
		}
	}
	return nil
}

// beginEventBuffer holds post-commit events until endEventBuffer. Used by Tx
// so observers see events only for transactions that actually committed.
func (s *MemStore) beginEventBuffer() {
	s.mu.Lock()
	s.buffering = true
	s.buffered = nil
	s.mu.Unlock()
}

// endEventBuffer stops buffering. With flush=true the held events are
// delivered; with flush=false (rollback) they are dropped.
func (s *MemStore) endEventBuffer(flush bool) {
	s.mu.Lock()
	events := s.buffered
	s.buffering = false
	s.buffered = nil
	observers := append([]func(Event){}, s.observers...)
	s.mu.Unlock()
	if !flush {
		return
	}
	for _, ev := range events {
		for _, o := range observers {
			o(ev)
		}
	}
}

// currentValueLocked returns the merged current value of one property.
// Caller holds at least the read lock.
func (s *MemStore) currentValueLocked(t *ontology.ObjectType, objType, id, prop string) any {
	row := s.mergedRowLocked(t, objType, id)
	if row == nil {
		return nil
	}
	return row[prop]
}

// mergedRowLocked merges base-table values with the edit store per property
// edit policy (elo_ontology.md §14). Vector properties are never included —
// they are returned only by KNN operations (elo_oag.md §4).
func (s *MemStore) mergedRowLocked(t *ontology.ObjectType, objType, id string) Row {
	base, ok := s.tables[objType][id]
	edits := s.edits[objType][id]
	if !ok && len(edits) == 0 {
		return nil
	}
	out := Row{}
	for k, v := range base {
		out[k] = v
	}
	for prop, history := range edits {
		if len(history) == 0 {
			continue
		}
		latest := history[len(history)-1]
		switch s.editPolicy(t, prop) {
		case ontology.EditPolicyPipelineWins:
			if _, inBase := base[prop]; inBase {
				continue // base table is authoritative
			}
			out[prop] = latest.Value
		default: // user_wins, user_only, function_wins — edit store wins
			out[prop] = latest.Value
		}
	}
	for _, p := range s.mergedProperties(t) {
		if p.IsVector() {
			delete(out, p.Name)
		}
	}
	return out
}

// Get returns one merged, permission-scoped object. Access denial and absence
// are indistinguishable (§17 — not found = access denied).
func (s *MemStore) Get(objType, id string, actor Actor) (Row, error) {
	t, err := s.objectType(objType)
	if err != nil {
		return nil, err
	}
	s.mu.RLock()
	row := s.mergedRowLocked(t, objType, id)
	s.mu.RUnlock()
	if row == nil {
		return nil, NotFound(objType, id)
	}
	visible, err := s.applyReadPolicy(t, actor, []Row{row})
	if err != nil {
		return nil, err
	}
	if len(visible) == 0 {
		return nil, NotFound(objType, id)
	}
	return visible[0], nil
}

// Delete removes an object honoring link cascade semantics
// (elo_ontology.md §16).
func (s *MemStore) Delete(objType, id string, actor Actor) error {
	t, err := s.objectType(objType)
	if err != nil {
		return err
	}
	if err := s.checkWrite(t, actor, SourceUser); err != nil {
		return err
	}
	s.mu.Lock()
	// Evaluate cascade rules where this type is the source.
	type cascadeOp struct {
		linkName, targetType, action string
		targets                      []string
	}
	var ops []cascadeOp
	for _, l := range s.snapshot.LinkTypes {
		if l.Spec.Source.Type != objType {
			continue
		}
		targets := s.links[l.Metadata.Name][id]
		if len(targets) == 0 {
			continue
		}
		action := l.Spec.OnSourceDelete
		if action == "" {
			action = "restrict"
		}
		if action == "restrict" {
			s.mu.Unlock()
			return fmt.Errorf("store: cannot delete %s/%s: %d linked %s objects exist via %s (on_source_delete: restrict)",
				objType, id, len(targets), l.Spec.Target.Type, l.Metadata.Name)
		}
		ops = append(ops, cascadeOp{l.Metadata.Name, l.Spec.Target.Type, action, targets})
	}
	now := s.clock()
	var events []Event
	for _, op := range ops {
		switch op.action {
		case "cascade":
			for _, tid := range op.targets {
				delete(s.tables[op.targetType], tid)
				delete(s.edits[op.targetType], tid) // cascade deletes edit history too (§16)
				delete(s.vectors[op.targetType], tid)
				s.appendAudit(AuditEntry{ObjectType: op.targetType, ObjectID: tid, Operation: "delete",
					ActorID: actor.ID, ActorRoles: actor.Roles, Timestamp: now})
				events = append(events, Event{ObjectType: op.targetType, ObjectID: tid, Deleted: true, Source: SourceUser, Actor: actor.ID, At: now})
			}
		case "set_null":
			// Reverse FK convention: the target row carries <reverseName>_id.
			for _, tid := range op.targets {
				if row := s.tables[op.targetType][tid]; row != nil {
					for k := range row {
						if v, ok := row[k].(string); ok && v == id {
							row[k] = nil
						}
					}
				}
			}
		case "detach":
			// link removal only, below
		}
		delete(s.links[op.linkName], id)
	}
	delete(s.tables[objType], id)
	delete(s.edits[objType], id)
	delete(s.vectors[objType], id)
	s.appendAudit(AuditEntry{ObjectType: objType, ObjectID: id, Operation: "delete",
		ActorID: actor.ID, ActorRoles: actor.Roles, Timestamp: now})
	events = append(events, Event{ObjectType: objType, ObjectID: id, Deleted: true, Source: SourceUser, Actor: actor.ID, At: now})
	observers := append([]func(Event){}, s.observers...)
	s.mu.Unlock()
	for _, ev := range events {
		for _, o := range observers {
			o(ev)
		}
	}
	return nil
}

// Link records one typed edge. The link must be declared in the snapshot.
func (s *MemStore) Link(linkName, sourceID, targetID string) error {
	var found bool
	for _, l := range s.snapshot.LinkTypes {
		if l.Metadata.Name == linkName {
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("store: unknown link type %q", linkName)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.links[linkName] == nil {
		s.links[linkName] = map[string][]string{}
	}
	for _, existing := range s.links[linkName][sourceID] {
		if existing == targetID {
			return nil
		}
	}
	s.links[linkName][sourceID] = append(s.links[linkName][sourceID], targetID)
	return nil
}

// EditHistory returns the edit log for one property (elo_ontology.md §14).
func (s *MemStore) EditHistory(objType, id, property string) ([]ontology.EditEntry, error) {
	if _, err := s.objectType(objType); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	history := s.edits[objType][id][property]
	return append([]ontology.EditEntry(nil), history...), nil
}

// RevertEdit drops all edits for a property, restoring the pipeline value
// (elo_ontology.md §14 — revert_edit).
func (s *MemStore) RevertEdit(objType, id, property string, actor Actor) error {
	t, err := s.objectType(objType)
	if err != nil {
		return err
	}
	if err := s.checkWrite(t, actor, SourceUser); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.edits[objType][id] != nil {
		delete(s.edits[objType][id], property)
	}
	s.appendAudit(AuditEntry{ObjectType: objType, ObjectID: id, Operation: "revert",
		ActorID: actor.ID, ActorRoles: actor.Roles, Property: property, Timestamp: s.clock()})
	return nil
}

// Audit returns the audit entries for one object (elo_ontology.md §17).
func (s *MemStore) Audit(objType, id string) []AuditEntry {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []AuditEntry
	for _, e := range s.audit {
		if e.ObjectType == objType && e.ObjectID == id {
			out = append(out, e)
		}
	}
	return out
}

// AppendAudit records an externally produced audit entry (the action engine
// uses this for operation: action records).
func (s *MemStore) AppendAudit(e AuditEntry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e.Timestamp.IsZero() {
		e.Timestamp = s.clock()
	}
	s.appendAudit(e)
}

func (s *MemStore) appendAudit(e AuditEntry) { s.audit = append(s.audit, e) }

// PutVector stores one embedding plus its provenance meta (elo_oag.md §4).
// Only the embedding Function runtime calls this.
func (s *MemStore) PutVector(objType, id, property string, vec []float32, meta VectorMeta) error {
	t, err := s.objectType(objType)
	if err != nil {
		return err
	}
	var dims int
	for _, p := range s.mergedProperties(t) {
		if p.Name == property && p.IsVector() {
			dims = p.Dimensions
		}
	}
	if dims == 0 {
		return fmt.Errorf("store: %s.%s is not a declared vector property", objType, property)
	}
	if len(vec) != dims {
		return fmt.Errorf("store: %s.%s expects %d dimensions, got %d (model/property mismatch — run `fab oag doctor`)",
			objType, property, dims, len(vec))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.vectors[objType] == nil {
		s.vectors[objType] = map[string]map[string][]float32{}
		s.vmeta[objType] = map[string]map[string]VectorMeta{}
	}
	if s.vectors[objType][id] == nil {
		s.vectors[objType][id] = map[string][]float32{}
		s.vmeta[objType][id] = map[string]VectorMeta{}
	}
	s.vectors[objType][id][property] = vec
	s.vmeta[objType][id][property] = meta
	return nil
}

// VectorMetaFor returns the provenance for one stored vector, if present.
func (s *MemStore) VectorMetaFor(objType, id, property string) (VectorMeta, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	m, ok := s.vmeta[objType][id][property]
	return m, ok
}

// Vector returns one stored embedding (the funnel's vector-index leg reads
// through this; vectors never travel through normal object reads).
func (s *MemStore) Vector(objType, id, property string) ([]float32, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	v, ok := s.vectors[objType][id][property]
	return v, ok
}

// IDs returns every object id of a type (unscoped — internal use: funnel
// rebuilds, backfills).
func (s *MemStore) IDs(objType string) []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	ids := make([]string, 0, len(s.tables[objType]))
	for id := range s.tables[objType] {
		ids = append(ids, id)
	}
	for id := range s.edits[objType] {
		if _, ok := s.tables[objType][id]; !ok {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}

// NotFoundError is the single error for both "does not exist" and "access
// denied" (elo_ontology.md §17 — prevents enumeration attacks).
type NotFoundError struct {
	ObjectType string
	ObjectID   string
}

func (e NotFoundError) Error() string {
	return fmt.Sprintf("%s %q not found", e.ObjectType, e.ObjectID)
}

// NotFound builds a NotFoundError.
func NotFound(objType, id string) error { return NotFoundError{objType, id} }

func equalValue(a, b any) bool { return fmt.Sprint(a) == fmt.Sprint(b) }
