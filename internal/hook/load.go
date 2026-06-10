package hook

import (
	"fmt"
	"sort"
	"strings"

	"github.com/fab-oss/foundry/internal/ontology"
)

// This file binds YAML hook declarations (parsed by internal/ontology LoadDir,
// elo_hooks.md §3) to in-process handler implementations keyed by entrypoint.

// HookFunc bundles the handler implementations one entrypoint can provide.
// Exactly the field matching the declared hook type must be non-nil; the
// Loader validates the pairing.
type HookFunc struct {
	PreAction     PreActionHandler
	PostAction    PostActionHandler
	ObjectUpdated ObjectUpdatedHandler
	OnEvent       EventHandler
}

// Loader populates a Registry from parsed ontology hooks plus a map of
// entrypoint name → implementation.
//
// Layer ordering: registrations keep the slice order of `hooks`, which is the
// within-layer declaration order from layer.yaml (elo_hooks.md §6). Cross-layer
// topological ordering is applied at dispatch time via LayerOrder.
type Loader struct {
	Registry *Registry
}

// Load validates every declaration and registers it. Validation is
// all-or-nothing: when any hook has an unknown type or a missing/mismatched
// implementation, nothing is registered and the error lists every offending
// entrypoint.
func (l Loader) Load(hooks []ontology.Hook, impls map[string]HookFunc) error {
	if l.Registry == nil {
		return fmt.Errorf("hook: Loader has no Registry")
	}
	regs := make([]Registration, 0, len(hooks))
	var problems []string
	for _, h := range hooks {
		reg, err := buildRegistration(h, impls)
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		regs = append(regs, reg)
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		return fmt.Errorf("hook: %d invalid declaration(s):\n  %s", len(problems), strings.Join(problems, "\n  "))
	}
	for _, reg := range regs {
		l.Registry.Register(reg)
	}
	return nil
}

func buildRegistration(h ontology.Hook, impls map[string]HookFunc) (Registration, error) {
	entry := h.Spec.Implementation.Entrypoint
	impl, found := impls[entry]
	reg := Registration{
		Name:       h.Metadata.Name,
		Layer:      h.Metadata.Layer,
		Action:     h.Spec.Target.Action,
		ObjectType: h.Spec.Target.ObjectType,
		Properties: h.Spec.Target.Properties,
		Event:      h.Spec.Target.Event,
	}
	if h.Spec.OnAbort != nil {
		reg.OnAbort = &Abort{ErrorCode: h.Spec.OnAbort.ErrorCode, Message: h.Spec.OnAbort.Message}
	}
	switch HookType(h.Spec.Type) {
	case PreAction:
		reg.Type = PreAction
		reg.PreAction = impl.PreAction
	case PostAction:
		reg.Type = PostAction
		reg.PostAction = impl.PostAction
	case OnObjectUpdated:
		reg.Type = OnObjectUpdated
		reg.ObjectUpdated = impl.ObjectUpdated
	case OnEvent:
		reg.Type = OnEvent
		reg.OnEvent = impl.OnEvent
	default:
		return Registration{}, fmt.Errorf("hook %s (entrypoint %s): unknown hook type %q", h.Metadata.Name, entry, h.Spec.Type)
	}
	if !found {
		return Registration{}, fmt.Errorf("hook %s: no implementation registered for entrypoint %q", h.Metadata.Name, entry)
	}
	if reg.PreAction == nil && reg.PostAction == nil && reg.ObjectUpdated == nil && reg.OnEvent == nil {
		return Registration{}, fmt.Errorf("hook %s (entrypoint %s): implementation does not provide a %s handler", h.Metadata.Name, entry, h.Spec.Type)
	}
	return reg, nil
}
