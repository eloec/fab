package function

import (
	"fmt"
	"sort"

	"github.com/fab-oss/foundry/internal/ontology"
)

// DetectCycles flags function chains that form a cycle. Cycles are a build
// error per elo_functions.md §10 — the production runtime is not the safety net.
//
// Algorithm:
//
//   1. Build a graph: for each Function f, draw edges from every property f
//      writes to every Function that triggers on changes to that
//      (object_type, property) pair.
//   2. Run DFS to detect cycles.
//
// Returns a non-nil error naming one cycle if any exist.
func DetectCycles(fns []ontology.Function) error {
	graph := buildGraph(fns)
	visited := map[string]int{} // 0 = unvisited, 1 = in stack, 2 = done
	stack := []string{}

	var visit func(name string) error
	visit = func(name string) error {
		switch visited[name] {
		case 1:
			// found a cycle — slice stack from where the loop closes
			for i, s := range stack {
				if s == name {
					return fmt.Errorf("function cycle: %v", stack[i:])
				}
			}
			return fmt.Errorf("function cycle including %s", name)
		case 2:
			return nil
		}
		visited[name] = 1
		stack = append(stack, name)
		downstreams := append([]string(nil), graph[name]...)
		sort.Strings(downstreams)
		for _, n := range downstreams {
			if err := visit(n); err != nil {
				return err
			}
		}
		stack = stack[:len(stack)-1]
		visited[name] = 2
		return nil
	}

	names := make([]string, 0, len(fns))
	for _, f := range fns {
		names = append(names, f.Metadata.Name)
	}
	sort.Strings(names)
	for _, n := range names {
		if err := visit(n); err != nil {
			return err
		}
	}
	return nil
}

func buildGraph(fns []ontology.Function) map[string][]string {
	// For each (object_type, property) pair, which functions trigger on it?
	triggers := map[string][]string{} // key = "objectType.property"
	for _, f := range fns {
		for _, t := range f.Spec.Trigger.OnObjectUpdated {
			if len(t.Properties) == 0 {
				triggers[t.ObjectType+".*"] = append(triggers[t.ObjectType+".*"], f.Metadata.Name)
				continue
			}
			for _, p := range t.Properties {
				triggers[t.ObjectType+"."+p] = append(triggers[t.ObjectType+"."+p], f.Metadata.Name)
			}
		}
	}
	graph := map[string][]string{}
	for _, f := range fns {
		for _, w := range f.Spec.Output.Writes {
			edges := triggers[w.ObjectType+"."+w.Property]
			edges = append(edges, triggers[w.ObjectType+".*"]...)
			for _, downstream := range edges {
				if downstream == f.Metadata.Name {
					continue
				}
				graph[f.Metadata.Name] = append(graph[f.Metadata.Name], downstream)
			}
		}
	}
	return graph
}
