package function

import (
	"context"
	"fmt"

	"github.com/fab-oss/foundry/internal/ontology"
)

// This file enforces the input.reads contract from elo_functions.md §2 and
// §10: "the OSDK injected into the function is scoped to exactly these object
// types and properties. A function cannot read what it hasn't declared."

// ScopeViolationError is returned when a function reads outside its declared
// input.reads. It names the violation so the author can fix the declaration.
type ScopeViolationError struct {
	Function   string
	ObjectType string
	Link       string // set when the violation is an undeclared via_link read
}

func (e *ScopeViolationError) Error() string {
	if e.Link != "" {
		return fmt.Sprintf("function %s: link %q (target %s) is not declared in input.reads", e.Function, e.Link, e.ObjectType)
	}
	return fmt.Sprintf("function %s: object type %s is not declared in input.reads", e.Function, e.ObjectType)
}

// IsScopeViolation reports whether err is a ScopeViolationError.
func IsScopeViolation(err error) bool {
	_, ok := err.(*ScopeViolationError)
	return ok
}

// NewScopedOSDK wraps inner so that reads are limited to spec.Input.Reads.
//
// Undeclared object types and links return a ScopeViolationError. Property
// scoping is enforced by projection: rows are filtered to the declared
// property list before the function sees them, so an undeclared property is
// physically unreadable.
func NewScopedOSDK(spec *ontology.Function, inner ScopedOSDK) ScopedOSDK {
	return &scopedOSDK{spec: spec, inner: inner}
}

type scopedOSDK struct {
	spec  *ontology.Function
	inner ScopedOSDK
}

func (s *scopedOSDK) Get(ctx context.Context, objectType, id string) (map[string]any, error) {
	read := s.findRead(objectType)
	if read == nil {
		return nil, &ScopeViolationError{Function: s.name(), ObjectType: objectType}
	}
	row, err := s.inner.Get(ctx, objectType, id)
	if err != nil {
		return nil, err
	}
	return project(row, read.Properties), nil
}

func (s *scopedOSDK) GetViaLink(ctx context.Context, sourceType, id, link string) (map[string]any, error) {
	read := s.findLinkRead(link)
	if read == nil {
		return nil, &ScopeViolationError{Function: s.name(), Link: link, ObjectType: sourceType}
	}
	row, err := s.inner.GetViaLink(ctx, sourceType, id, link)
	if err != nil {
		return nil, err
	}
	return project(row, read.Properties), nil
}

func (s *scopedOSDK) name() string { return s.spec.Metadata.Name }

// findRead returns the declared read for objectType, regardless of how it is
// reached (directly or via a link).
func (s *scopedOSDK) findRead(objectType string) *ontology.FunctionRead {
	for i := range s.spec.Spec.Input.Reads {
		if s.spec.Spec.Input.Reads[i].ObjectType == objectType {
			return &s.spec.Spec.Input.Reads[i]
		}
	}
	return nil
}

func (s *scopedOSDK) findLinkRead(link string) *ontology.FunctionRead {
	for i := range s.spec.Spec.Input.Reads {
		if s.spec.Spec.Input.Reads[i].ViaLink == link {
			return &s.spec.Spec.Input.Reads[i]
		}
	}
	return nil
}

// project filters row to the declared properties. An empty declaration keeps
// the whole row (the read covers the full type).
func project(row map[string]any, props []string) map[string]any {
	if row == nil || len(props) == 0 {
		return row
	}
	out := make(map[string]any, len(props))
	for _, p := range props {
		if v, ok := row[p]; ok {
			out[p] = v
		}
	}
	return out
}
