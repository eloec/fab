package store

import (
	"errors"
	"testing"

	"github.com/fab-oss/foundry/internal/ontology"
)

// testSnapshot builds the marine-flavored schema the plan docs use throughout.
func testSnapshot() *ontology.Snapshot {
	obj := func(name, pk string, props ...ontology.Property) ontology.ObjectType {
		o := ontology.ObjectType{}
		o.Kind = ontology.KindObjectType
		o.Metadata.Name = name
		o.Spec.PrimaryKey = pk
		o.Spec.Properties = props
		return o
	}
	vessel := obj("Vessel", "id",
		ontology.Property{Name: "id", Type: "string"},
		ontology.Property{Name: "name", Type: "string", Indexed: true},
		ontology.Property{Name: "flag_state", Type: "string"},
		ontology.Property{Name: "fleet_id", Type: "string"},
		ontology.Property{Name: "risk_score", Type: "float", EditPolicy: "function_wins"},
		ontology.Property{Name: "email", Type: "string", EditPolicy: "user_wins"},
		ontology.Property{Name: "notes", Type: "string", EditPolicy: "user_only"},
		ontology.Property{Name: "internal_risk_notes", Type: "string", Visibility: "restricted"},
		ontology.Property{Name: "name_embedding", Type: "vector", Dimensions: 4},
	)
	voyage := obj("Voyage", "id",
		ontology.Property{Name: "id", Type: "string"},
		ontology.Property{Name: "status", Type: "string"},
	)
	link := ontology.LinkType{}
	link.Kind = ontology.KindLinkType
	link.Metadata.Name = "vessel_voyages"
	link.Spec.Source = ontology.TypeRef{Type: "Vessel"}
	link.Spec.Target = ontology.TypeRef{Type: "Voyage"}
	link.Spec.Cardinality = "one_to_many"
	link.Spec.OnSourceDelete = "restrict"

	pol := ontology.AccessPolicy{}
	pol.Kind = ontology.KindAccessPolicy
	pol.Metadata.Name = "vessel_access"
	pol.Spec.ObjectType = "Vessel"
	pol.Spec.Rules = []ontology.AccessRule{
		{Role: "fleet_manager", Operations: []string{"read", "write"}, RowFilter: "object.fleet_id = actor.fleet_id"},
		{Role: "analyst", Operations: []string{"read"}, ExcludeProperties: []string{"internal_risk_notes"}},
		{Role: "compliance_officer", Operations: []string{"read"}},
	}
	pol.Spec.ActionRules = []ontology.AccessActionRule{
		{Action: "RerouteVessel", Role: "fleet_manager", Condition: "object.fleet_id = actor.fleet_id"},
	}

	fn := ontology.Function{}
	fn.Kind = ontology.KindFunction
	fn.Metadata.Name = "calculate_risk_score"
	fn.Spec.Output.Writes = []ontology.FunctionWrite{{ObjectType: "Vessel", Property: "risk_score"}}
	embedFn := ontology.Function{}
	embedFn.Kind = ontology.KindFunction
	embedFn.Metadata.Name = "embed_vessel"
	embedFn.Spec.Output.Writes = []ontology.FunctionWrite{{ObjectType: "Vessel", Property: "name_embedding"}}

	return &ontology.Snapshot{
		Name: "test", Version: "1.0.0",
		ObjectTypes:    []ontology.ObjectType{vessel, voyage},
		LinkTypes:      []ontology.LinkType{link},
		AccessPolicies: []ontology.AccessPolicy{pol},
		Functions:      []ontology.Function{fn, embedFn},
	}
}

func seedVessels(t *testing.T, s *MemStore) {
	t.Helper()
	rows := []Row{
		{"name": "Maersk Sealand", "flag_state": "LR", "fleet_id": "f_1", "internal_risk_notes": "clean record"},
		{"name": "Bandar Trader", "flag_state": "IR", "fleet_id": "f_2", "internal_risk_notes": "watchlist"},
		{"name": "Nordic Star", "flag_state": "NO", "fleet_id": "f_1", "internal_risk_notes": "none"},
	}
	for i, r := range rows {
		id := []string{"v1", "v2", "v3"}[i]
		r["id"] = id
		if err := s.Upsert("Vessel", id, r, SourcePipeline, System); err != nil {
			t.Fatal(err)
		}
	}
}

func TestEditPolicyMerge(t *testing.T) {
	s := NewMemStore(testSnapshot())
	seedVessels(t, s)
	alice := Actor{ID: "alice", Roles: []string{"compliance_officer"}}

	// user edit on a user_wins property survives a pipeline re-sync
	if err := s.Upsert("Vessel", "v1", Row{"email": "corrected@corp.com"}, SourceUser, Actor{ID: "alice", Roles: []string{"fleet_manager"}, Attrs: map[string]any{"fleet_id": "f_1"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Upsert("Vessel", "v1", Row{"email": "stale@crm.example"}, SourcePipeline, System); err != nil {
		t.Fatal(err)
	}
	row, err := s.Get("Vessel", "v1", alice)
	if err != nil {
		t.Fatal(err)
	}
	if row["email"] != "corrected@corp.com" {
		t.Errorf("user_wins property overwritten by pipeline: %v", row["email"])
	}

	// pipeline never writes user_only
	if err := s.Upsert("Vessel", "v1", Row{"notes": "from pipeline"}, SourcePipeline, System); err != nil {
		t.Fatal(err)
	}
	row, _ = s.Get("Vessel", "v1", alice)
	if _, ok := row["notes"]; ok {
		t.Error("pipeline wrote a user_only property")
	}

	// revert restores the pipeline value
	if err := s.RevertEdit("Vessel", "v1", "email", System); err != nil {
		t.Fatal(err)
	}
	row, _ = s.Get("Vessel", "v1", alice)
	if row["email"] != "stale@crm.example" {
		t.Errorf("revert did not restore pipeline value: %v", row["email"])
	}

	hist, err := s.EditHistory("Vessel", "v1", "notes")
	if err != nil || len(hist) != 0 {
		t.Errorf("unexpected history %v err %v", hist, err)
	}
}

func TestAccessControl(t *testing.T) {
	s := NewMemStore(testSnapshot())
	seedVessels(t, s)

	manager := Actor{ID: "m", Roles: []string{"fleet_manager"}, Attrs: map[string]any{"fleet_id": "f_1"}}
	analyst := Actor{ID: "a", Roles: []string{"analyst"}}
	compliance := Actor{ID: "c", Roles: []string{"compliance_officer"}}
	stranger := Actor{ID: "s", Roles: []string{"intern"}}

	// fleet manager sees only their fleet
	rows, err := s.NewObjectSet("Vessel", manager).All()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Errorf("fleet_manager sees %d vessels, want 2", len(rows))
	}

	// analyst sees all but not restricted properties
	rows, _ = s.NewObjectSet("Vessel", analyst).All()
	if len(rows) != 3 {
		t.Errorf("analyst sees %d vessels, want 3", len(rows))
	}
	if _, ok := rows[0]["internal_risk_notes"]; ok {
		t.Error("analyst can read excluded property")
	}

	// compliance sees everything including restricted
	rows, _ = s.NewObjectSet("Vessel", compliance).All()
	if _, ok := rows[0]["internal_risk_notes"]; !ok {
		t.Error("compliance_officer should read restricted property")
	}

	// not found = access denied: same error for missing and denied
	_, errMissing := s.Get("Vessel", "nope", compliance)
	_, errDenied := s.Get("Vessel", "v2", manager) // v2 is fleet f_2
	var nfa, nfb NotFoundError
	if !errors.As(errMissing, &nfa) || !errors.As(errDenied, &nfb) {
		t.Errorf("expected NotFoundError for both: %v / %v", errMissing, errDenied)
	}

	// actor with no matching rule sees nothing
	rows, _ = s.NewObjectSet("Vessel", stranger).All()
	if len(rows) != 0 {
		t.Errorf("stranger sees %d vessels, want 0", len(rows))
	}

	// action rule: manager may reroute own fleet only
	v1, _ := s.Get("Vessel", "v1", manager)
	if err := s.CheckActionRule("Vessel", "RerouteVessel", manager, v1); err != nil {
		t.Errorf("manager should reroute own vessel: %v", err)
	}
	v2, _ := s.Get("Vessel", "v2", compliance)
	if err := s.CheckActionRule("Vessel", "RerouteVessel", manager, v2); err == nil {
		t.Error("manager rerouted a foreign-fleet vessel")
	}
}

func TestObjectSetOperators(t *testing.T) {
	s := NewMemStore(testSnapshot())
	seedVessels(t, s)
	sys := System

	// link traversal
	for _, v := range []Row{{"id": "voy1", "status": "active"}, {"id": "voy2", "status": "completed"}} {
		if err := s.Upsert("Voyage", v["id"].(string), v, SourcePipeline, sys); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Link("vessel_voyages", "v1", "voy1"); err != nil {
		t.Fatal(err)
	}
	if err := s.Link("vessel_voyages", "v1", "voy2"); err != nil {
		t.Fatal(err)
	}

	voyages, err := s.NewObjectSet("Vessel", sys).Filter("id", "v1").Traverse("vessel_voyages").Filter("status", "completed").All()
	if err != nil {
		t.Fatal(err)
	}
	if len(voyages) != 1 || voyages[0]["id"] != "voy2" {
		t.Errorf("traverse: got %v", voyages)
	}

	// reverse traversal (search-around)
	vessels, err := s.NewObjectSet("Voyage", sys).Filter("status", "active").Traverse("vessel_voyages", "reverse").All()
	if err != nil {
		t.Fatal(err)
	}
	if len(vessels) != 1 || vessels[0]["id"] != "v1" {
		t.Errorf("reverse traverse: got %v", vessels)
	}

	// filter suffixes + sort + limit
	got, _ := s.NewObjectSet("Vessel", sys).Filter("flag_state__in", []string{"IR", "NO"}).SortBy("-name").Limit(1).All()
	if len(got) != 1 || got[0]["name"] != "Nordic Star" {
		t.Errorf("filter/sort/limit: got %v", got)
	}

	// aggregate
	agg, err := s.NewObjectSet("Vessel", sys).Aggregate(map[string]string{"n": "count()", "fleets": "count(fleet_id)"})
	if err != nil || agg["n"] != 3 {
		t.Errorf("aggregate: %v err %v", agg, err)
	}

	// cascade restrict blocks delete while linked
	if err := s.Delete("Vessel", "v1", sys); err == nil {
		t.Error("restrict cascade allowed delete with linked voyages")
	}
}

func TestVectorAndMatch(t *testing.T) {
	s := NewMemStore(testSnapshot())
	seedVessels(t, s)
	sys := System

	vecs := map[string][]float32{
		"v1": {1, 0, 0, 0},
		"v2": {0, 1, 0, 0},
		"v3": {0.9, 0.1, 0, 0},
	}
	for id, v := range vecs {
		if err := s.PutVector("Vessel", id, "name_embedding", v, VectorMeta{Model: "test-embed", ContentHash: "h"}); err != nil {
			t.Fatal(err)
		}
	}

	// dimension mismatch is rejected
	if err := s.PutVector("Vessel", "v1", "name_embedding", []float32{1, 2}, VectorMeta{}); err == nil {
		t.Error("dimension mismatch accepted")
	}

	// vectors never returned by default
	row, _ := s.Get("Vessel", "v1", sys)
	if _, ok := row["name_embedding"]; ok {
		t.Error("vector property returned by a normal read")
	}

	// nearest within a symbolic pre-filter
	rows, scores, err := s.NewObjectSet("Vessel", sys).
		Filter("fleet_id", "f_1").
		Nearest("name_embedding", []float32{1, 0, 0, 0}, 2).
		AllScored()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0]["id"] != "v1" {
		t.Errorf("nearest: got %v", rows)
	}
	if scores["v1"] <= scores["v3"] {
		t.Errorf("expected v1 closer than v3: %v", scores)
	}
	// v2 was excluded by the pre-filter even though its vector exists
	for _, r := range rows {
		if r["id"] == "v2" {
			t.Error("pre-filter did not bound the KNN candidate set")
		}
	}

	// lexical match
	rows, _, err = s.NewObjectSet("Vessel", sys).Match("name", "nordic star").AllScored()
	if err != nil || len(rows) == 0 || rows[0]["id"] != "v3" {
		t.Errorf("match: rows %v err %v", rows, err)
	}
}

func TestAuditTrail(t *testing.T) {
	s := NewMemStore(testSnapshot())
	seedVessels(t, s)
	entries := s.Audit("Vessel", "v1")
	if len(entries) == 0 {
		t.Fatal("no audit entries for pipeline writes")
	}
	if entries[0].Operation != "write" {
		t.Errorf("operation = %s", entries[0].Operation)
	}
}

func TestEventsEmitted(t *testing.T) {
	s := NewMemStore(testSnapshot())
	var events []Event
	s.Subscribe(func(e Event) { events = append(events, e) })
	seedVessels(t, s)
	if len(events) != 3 {
		t.Fatalf("got %d events, want 3", len(events))
	}
	if events[0].Changed["name"] == nil {
		t.Error("event missing changed properties")
	}
	// unchanged re-upsert emits nothing
	n := len(events)
	_ = s.Upsert("Vessel", "v1", Row{"flag_state": "LR"}, SourcePipeline, System)
	if len(events) != n {
		t.Error("no-op write emitted an event")
	}
}
