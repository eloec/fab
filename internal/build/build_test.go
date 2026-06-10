package build_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/fab-oss/foundry/internal/build"
)

func TestPipelineStopsOnFirstErrorByDefault(t *testing.T) {
	ran := []string{}
	p := build.Pipeline{Steps: []build.Step{
		{Name: "a", Run: func() error { ran = append(ran, "a"); return nil }},
		{Name: "b", Run: func() error { ran = append(ran, "b"); return errors.New("boom") }},
		{Name: "c", Run: func() error { ran = append(ran, "c"); return nil }},
	}}
	err := p.Run()
	if err == nil {
		t.Fatal("expected error from step b")
	}
	if len(ran) != 2 || ran[0] != "a" || ran[1] != "b" {
		t.Errorf("ran: %v want [a b]", ran)
	}
}

func TestPipelineContinueOnErrorRunsAllSteps(t *testing.T) {
	ran := []string{}
	p := build.Pipeline{
		ContinueOnError: true,
		Steps: []build.Step{
			{Name: "a", Run: func() error { ran = append(ran, "a"); return errors.New("a-fail") }},
			{Name: "b", Run: func() error { ran = append(ran, "b"); return errors.New("b-fail") }},
		},
	}
	if err := p.Run(); err == nil {
		t.Fatal("expected joined error")
	}
	if len(ran) != 2 {
		t.Errorf("ran %v want all", ran)
	}
}

func TestSStateHitMissCycle(t *testing.T) {
	root := t.TempDir()
	// Seed an "input" file used as part of the cache key.
	input := filepath.Join(root, "schema.yaml")
	if err := os.WriteFile(input, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	key := build.Key("meta-marine", "1.0.0", []string{input})

	s := build.SState{Root: root}
	if s.Hit(key) {
		t.Fatal("fresh sstate should miss")
	}
	if err := s.Store(key, map[string][]byte{"out.go": []byte("// gen")}); err != nil {
		t.Fatal(err)
	}
	if !s.Hit(key) {
		t.Fatal("after Store, Hit must be true")
	}
	got, err := s.Restore(key)
	if err != nil {
		t.Fatal(err)
	}
	if string(got["out.go"]) != "// gen" {
		t.Errorf("restore returned: %v", got)
	}

	// Modifying input changes the key — fresh miss.
	if err := os.WriteFile(input, []byte("hello world"), 0o644); err != nil {
		t.Fatal(err)
	}
	newKey := build.Key("meta-marine", "1.0.0", []string{input})
	if newKey == key {
		t.Fatal("key did not change with input mutation")
	}
	if s.Hit(newKey) {
		t.Errorf("changed input should miss the cache")
	}
}
