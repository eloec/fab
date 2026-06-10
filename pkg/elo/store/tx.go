package store

// Tx is a write buffer with transactional semantics for the action engine
// (elo_ontology.md §15 — one action = one transaction). Writes staged on the
// Tx are invisible to other readers until Commit; dropping the Tx without
// Commit is a rollback. Events for buffered writes fire only after Commit,
// which is what makes post-commit hooks and Functions observe a consistent
// state.
type Tx struct {
	store  *MemStore
	staged []stagedWrite
	links  []stagedLink
}

type stagedWrite struct {
	objType string
	id      string
	values  Row
	source  WriteSource
	actor   Actor
}

type stagedLink struct {
	link     string
	sourceID string
	targetID string
}

// Begin opens a write buffer. MemStore applies buffered writes atomically
// under its lock at Commit.
func (s *MemStore) Begin() *Tx { return &Tx{store: s} }

// Upsert stages one write.
func (t *Tx) Upsert(objType, id string, values Row, source WriteSource, actor Actor) {
	t.staged = append(t.staged, stagedWrite{objType, id, values, source, actor})
}

// Link stages one link creation.
func (t *Tx) Link(link, sourceID, targetID string) {
	t.links = append(t.links, stagedLink{link, sourceID, targetID})
}

// Get reads through the buffer: staged values overlay the committed state, so
// post-action hooks running inside the transaction see the action's writes
// (elo_hooks.md §5 — post-action hooks share the action's transaction).
func (t *Tx) Get(objType, id string, actor Actor) (Row, error) {
	base, err := t.store.Get(objType, id, actor)
	if err != nil {
		if _, isNF := err.(NotFoundError); !isNF {
			return nil, err
		}
		base = nil
	}
	var overlay Row
	for _, w := range t.staged {
		if w.objType == objType && w.id == id {
			if overlay == nil {
				overlay = Row{}
			}
			for k, v := range w.values {
				overlay[k] = v
			}
		}
	}
	if base == nil && overlay == nil {
		return nil, NotFound(objType, id)
	}
	out := Row{}
	for k, v := range base {
		out[k] = v
	}
	for k, v := range overlay {
		out[k] = v
	}
	return out, nil
}

// Commit applies every staged write through the store's normal write path —
// validation, edit policy routing, audit, and post-commit events all apply.
// The first failing write aborts the commit and undoes prior writes from this
// transaction so the commit is all-or-nothing.
func (t *Tx) Commit() error {
	// Snapshot rollback state for the touched objects.
	type undo struct {
		objType string
		id      string
	}
	touched := map[undo]bool{}
	for _, w := range t.staged {
		touched[undo{w.objType, w.id}] = true
	}
	t.store.mu.Lock()
	backupTables := map[undo]Row{}
	backupEdits := map[undo]map[string][]struct{}{}
	_ = backupEdits
	for u := range touched {
		if row, ok := t.store.tables[u.objType][u.id]; ok {
			cp := Row{}
			for k, v := range row {
				cp[k] = v
			}
			backupTables[u] = cp
		}
	}
	backupEditLens := map[undo]map[string]int{}
	for u := range touched {
		lens := map[string]int{}
		for prop, hist := range t.store.edits[u.objType][u.id] {
			lens[prop] = len(hist)
		}
		backupEditLens[u] = lens
	}
	t.store.mu.Unlock()

	rollback := func() {
		t.store.mu.Lock()
		defer t.store.mu.Unlock()
		for u := range touched {
			if cp, ok := backupTables[u]; ok {
				t.store.tables[u.objType][u.id] = cp
			} else if t.store.tables[u.objType] != nil {
				delete(t.store.tables[u.objType], u.id)
			}
			if edits := t.store.edits[u.objType][u.id]; edits != nil {
				for prop := range edits {
					if n, ok := backupEditLens[u][prop]; ok {
						edits[prop] = edits[prop][:n]
					} else {
						delete(edits, prop)
					}
				}
			}
		}
	}

	t.store.beginEventBuffer()
	for _, w := range t.staged {
		if err := t.store.Upsert(w.objType, w.id, w.values, w.source, w.actor); err != nil {
			rollback()
			t.store.endEventBuffer(false) // rollback — drop held events
			return err
		}
	}
	for _, l := range t.links {
		if err := t.store.Link(l.link, l.sourceID, l.targetID); err != nil {
			rollback()
			t.store.endEventBuffer(false)
			return err
		}
	}
	t.staged, t.links = nil, nil
	t.store.endEventBuffer(true) // commit — deliver events now
	return nil
}
