package hook

import (
	"context"
	"fmt"
	"sort"
)

// LayerOrder maps layer name → topological index. The runtime builds this from
// the resolved layer plan and passes it to the dispatcher; foundation layers
// get the lowest indices and so fire first (elo_hooks.md §6).
type LayerOrder map[string]int

// DispatchPreAction runs every pre-action handler for the action.
//
// On Abort the dispatcher stops and returns the Abort to the caller — the
// remaining hooks do not run. Any other error is also propagated; its
// classification (validation vs. internal) is the caller's job.
func DispatchPreAction(ctx context.Context, r *Registry, action string, order LayerOrder, hctx PreActionContext) error {
	hooks := sortByLayer(r.PreActionFor(action), order)
	for _, h := range hooks {
		if h.PreAction == nil {
			continue
		}
		if err := h.PreAction(ctx, hctx); err != nil {
			return err
		}
	}
	return nil
}

// DispatchPostAction runs every post-action handler. Errors are returned to
// the caller, which (per elo_hooks.md §7) rolls back the action's transaction.
func DispatchPostAction(ctx context.Context, r *Registry, action string, order LayerOrder, hctx PostActionContext) error {
	hooks := sortByLayer(r.PostActionFor(action), order)
	for _, h := range hooks {
		if h.PostAction == nil {
			continue
		}
		if err := h.PostAction(ctx, hctx); err != nil {
			return fmt.Errorf("post-action %s/%s: %w", h.Layer, action, err)
		}
	}
	return nil
}

// DispatchObjectUpdated invokes async handlers for objectType and reports the
// last error encountered. Production runtimes will retry per handler with
// backoff; here we keep semantics simple and let the caller handle retries.
func DispatchObjectUpdated(ctx context.Context, r *Registry, order LayerOrder, hctx ObjectUpdatedContext) []error {
	hooks := sortByLayer(r.ObjectUpdatedFor(hctx.ObjectType), order)
	var errs []error
	for _, h := range hooks {
		if !propertiesMatch(h.Properties, hctx.ChangedProperties) {
			continue
		}
		if h.ObjectUpdated == nil {
			continue
		}
		if err := h.ObjectUpdated(ctx, hctx); err != nil {
			errs = append(errs, err)
		}
	}
	return errs
}

// DispatchEvent invokes async on-event handlers.
func DispatchEvent(ctx context.Context, r *Registry, order LayerOrder, hctx EventContext) []error {
	hooks := sortByLayer(r.OnEventFor(hctx.Event), order)
	var errs []error
	for _, h := range hooks {
		if h.OnEvent == nil {
			continue
		}
		if err := h.OnEvent(ctx, hctx); err != nil {
			errs = append(errs, err)
		}
	}
	return errs
}

// sortByLayer orders hooks by (layerIndex, declaration order). Stable sort so
// declaration order within a layer is preserved.
func sortByLayer(hs []Registration, order LayerOrder) []Registration {
	out := append([]Registration(nil), hs...)
	sort.SliceStable(out, func(i, j int) bool {
		oi, oj := order[out[i].Layer], order[out[j].Layer]
		if oi != oj {
			return oi < oj
		}
		return out[i].Order < out[j].Order
	})
	return out
}

// propertiesMatch implements the Properties filter from elo_hooks.md §3.
// An empty filter matches everything; otherwise the change must touch at
// least one of the listed properties.
func propertiesMatch(filter []string, changed map[string]Change) bool {
	if len(filter) == 0 {
		return true
	}
	for _, p := range filter {
		if _, ok := changed[p]; ok {
			return true
		}
	}
	return false
}
