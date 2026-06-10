// Package runtime is the support library every generated OSDK imports
// (elo_osdk.md). Generated packages embed their scoped ontology snapshot and
// call into this runtime; apps import the generated package, never this one
// directly, and never the database (design rule 1).
//
// The default backend is the in-process ELO store with optional file
// persistence (FAB_STORE_FILE) — the local-dev storage path. The PostgreSQL
// backend slots in behind the same engine boundary without regenerating any
// OSDK (elo_ontology.md §18).
package runtime

import (
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/fab-oss/foundry/internal/ontology"
	"github.com/fab-oss/foundry/pkg/elo/action"
	"github.com/fab-oss/foundry/pkg/elo/store"
)

// Re-exported types so generated code (and app code) needs only this import.
type (
	// Actor is the authenticated identity all OSDK calls run as.
	Actor = store.Actor
	// Row is one untyped object row (generated code maps these to structs).
	Row = store.Row
	// EditEntry is one edit-store record (elo_ontology.md §14).
	EditEntry = ontology.EditEntry
	// ObjectSet is the lazy query handle (elo_ontology.md §2, elo_oag.md §8).
	ObjectSet = store.ObjectSet
)

// System is the privileged framework actor.
var System = store.System

// Client is the runtime handle a generated OSDK wraps. It binds an actor to
// an engine: every read and write is permission-scoped to that actor.
type Client struct {
	Store   *store.MemStore
	Actions *action.Engine
	Actor   Actor

	version   string
	queries   map[string]string // compiled query key → SQL (elo_osdk.md §5)
	storeFile string
}

// Config is what Connect needs. Generated code supplies SnapshotJSON (its
// embedded, token-scoped snapshot) and Version.
type Config struct {
	SnapshotJSON string
	Version      string
	Actor        Actor
	// CompiledQueries maps version-pinned keys to SQL. The in-process engine
	// serves the structured default queries natively; raw-SQL declared
	// queries need the SQL backend.
	CompiledQueries map[string]string
}

// Connect builds a Client from an embedded snapshot. When FAB_STORE_FILE is
// set the store loads from it and Save persists back — the dev loop.
func Connect(cfg Config) (*Client, error) {
	var doc struct {
		Name string `json:"name"`
	}
	_ = json.Unmarshal([]byte(cfg.SnapshotJSON), &doc)
	snap, err := ParseSnapshot(cfg.SnapshotJSON)
	if err != nil {
		return nil, fmt.Errorf("osdk: embedded snapshot is corrupt: %w", err)
	}
	st := store.NewMemStore(snap)
	c := &Client{
		Store:   st,
		Actions: &action.Engine{Store: st},
		Actor:   cfg.Actor,
		version: cfg.Version,
		queries: cfg.CompiledQueries,
	}
	if path := os.Getenv("FAB_STORE_FILE"); path != "" {
		if err := st.LoadFile(path); err != nil {
			return nil, err
		}
		c.storeFile = path
	}
	return c, nil
}

// NewClient wraps an existing store — the path tests and assemblies use to
// share one store across OSDKs.
func NewClient(st *store.MemStore, actor Actor, version string, queries map[string]string) *Client {
	return &Client{Store: st, Actions: &action.Engine{Store: st}, Actor: actor, version: version, queries: queries}
}

// Save persists the dev store when FAB_STORE_FILE is configured.
func (c *Client) Save() error {
	if c.storeFile == "" {
		return nil
	}
	return c.Store.SaveFile(c.storeFile)
}

// Version returns the ontology version this OSDK was generated against
// (elo_osdk.md §7 — app pinning).
func (c *Client) Version() string { return c.version }

// NewSet starts a lazy ObjectSet scoped to the client's actor.
func (c *Client) NewSet(objType string) *store.ObjectSet {
	return c.Store.NewObjectSet(objType, c.Actor)
}

// Get reads one object (not found = access denied, §17).
func (c *Client) Get(objType, id string) (Row, error) {
	return c.Store.Get(objType, id, c.Actor)
}

// Write performs a direct OSDK write — treated as a user edit
// (elo_ontology.md §14: direct OSDK writes go to the edit store).
func (c *Client) Write(objType, id string, values Row) error {
	return c.Store.Upsert(objType, id, values, store.SourceUser, c.Actor)
}

// Create inserts a new object as a user write.
func (c *Client) Create(objType, id string, values Row) error {
	return c.Store.Upsert(objType, id, values, store.SourceUser, c.Actor)
}

// Delete removes an object honoring cascade semantics (§16).
func (c *Client) Delete(objType, id string) error {
	return c.Store.Delete(objType, id, c.Actor)
}

// InvokeAction executes a named action through the action engine.
func (c *Client) InvokeAction(name, objectID string, params map[string]any) error {
	_, err := c.Actions.Execute(action.Call{Action: name, ObjectID: objectID, Params: params, Actor: c.Actor})
	return err
}

// EditHistory returns the per-property edit log (elo_ontology.md §14).
func (c *Client) EditHistory(objType, id, property string) ([]EditEntry, error) {
	return c.Store.EditHistory(objType, id, property)
}

// RevertEdit restores the pipeline value for one property.
func (c *Client) RevertEdit(objType, id, property string) error {
	return c.Store.RevertEdit(objType, id, property, c.Actor)
}

// ExecQuery runs a pre-compiled query by version-pinned key (elo_osdk.md
// §4–§5). Structured default queries (find_by_*, list) execute natively on
// the in-process engine; raw-SQL declared queries require the SQL backend and
// return a structured error on the dev store.
func (c *Client) ExecQuery(key string, params map[string]any) ([]Row, error) {
	sql, ok := c.queries[key]
	if !ok {
		return nil, fmt.Errorf("osdk: query key %q is not in this OSDK's compiled module — regenerate with `fab osdk generate`", key)
	}
	if plan, ok := parseDefaultQuery(key, sql); ok {
		set := c.NewSet(plan.objectType)
		if plan.filterProp != "" {
			v := params[plan.filterProp]
			if v == nil {
				v = params["value"]
			}
			set = set.Filter(plan.filterProp, v)
		}
		return set.All()
	}
	return nil, fmt.Errorf("osdk: query %q is raw SQL; the in-process dev store cannot execute it — point the runtime at the SQL backend (gen/sql/objects.sql provisions it)", key)
}

// queryPlan is the structured form of a default compiled query.
type queryPlan struct {
	objectType string
	filterProp string
}

// parseDefaultQuery recovers the structured plan from a compiled default
// query's SQL shape (SELECT cols FROM table [WHERE prop = $1]).
func parseDefaultQuery(_ string, sql string) (queryPlan, bool) {
	var table, prop string
	// Simple split-based parse — compiled SQL is generator-controlled.
	fields := splitFields(sql)
	for i, f := range fields {
		if f == "FROM" && i+1 < len(fields) {
			table = fields[i+1]
		}
		if f == "WHERE" && i+1 < len(fields) {
			prop = fields[i+1]
		}
	}
	if table == "" {
		return queryPlan{}, false
	}
	return queryPlan{objectType: tableToType(table), filterProp: prop}, true
}

func splitFields(s string) []string {
	var out []string
	cur := ""
	for _, r := range s {
		if r == ' ' || r == '\n' || r == '\t' || r == ',' {
			if cur != "" {
				out = append(out, cur)
				cur = ""
			}
		} else {
			cur += string(r)
		}
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}

// tableToType converts snake_case back to the PascalCase type name
// (customer → Customer, doc_chunk → DocChunk).
func tableToType(table string) string {
	out := ""
	up := true
	for _, r := range table {
		if r == '_' {
			up = true
			continue
		}
		if up && r >= 'a' && r <= 'z' {
			out += string(r - 32)
		} else {
			out += string(r)
		}
		up = false
	}
	return out
}

// ParseSnapshot decodes a snapshot JSON document (the embedded scoped
// snapshot a generated OSDK carries).
func ParseSnapshot(jsonDoc string) (*ontology.Snapshot, error) {
	var doc struct {
		Name           string                  `json:"name"`
		Version        string                  `json:"version"`
		GitRef         string                  `json:"git_ref"`
		CreatedAt      time.Time               `json:"created_at"`
		Layers         []string                `json:"layers"`
		ObjectTypes    []ontology.ObjectType   `json:"object_types"`
		LinkTypes      []ontology.LinkType     `json:"link_types"`
		Interfaces     []ontology.Interface    `json:"interfaces"`
		Aspects        []ontology.Aspect       `json:"aspects"`
		ActionTypes    []ontology.ActionType   `json:"action_types"`
		AccessPolicies []ontology.AccessPolicy `json:"access_policies"`
		Functions      []ontology.Function     `json:"functions"`
		Pipelines      []ontology.Pipeline     `json:"pipelines"`
		Queries        []ontology.Query        `json:"queries"`
		Hooks          []ontology.Hook         `json:"hooks"`
		Retrievers     []ontology.Retriever    `json:"retrievers"`
	}
	if err := json.Unmarshal([]byte(jsonDoc), &doc); err != nil {
		return nil, err
	}
	return &ontology.Snapshot{
		Name: doc.Name, Version: doc.Version, GitRef: doc.GitRef, CreatedAt: doc.CreatedAt, Layers: doc.Layers,
		ObjectTypes: doc.ObjectTypes, LinkTypes: doc.LinkTypes, Interfaces: doc.Interfaces,
		Aspects: doc.Aspects, ActionTypes: doc.ActionTypes, AccessPolicies: doc.AccessPolicies,
		Functions: doc.Functions, Pipelines: doc.Pipelines, Queries: doc.Queries,
		Hooks: doc.Hooks, Retrievers: doc.Retrievers,
	}, nil
}
