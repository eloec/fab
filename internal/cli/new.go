package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/fab-oss/foundry/internal/agentic"
	"github.com/fab-oss/foundry/internal/app"
	"github.com/fab-oss/foundry/internal/foundry"
	"github.com/fab-oss/foundry/internal/jsonout"
	"github.com/fab-oss/foundry/internal/layer"
	"github.com/fab-oss/foundry/internal/logx"
	"github.com/fab-oss/foundry/internal/ontology"
	"github.com/spf13/cobra"
)

// newNewCmd implements `fab new` — the scaffolding surface from
// elo_agentic.md §4. Per P9, every scaffold is a working starting point:
// valid YAML, valid proto, parsing Go — never a tree of TODO placeholders.
// Each scaffold includes a CLAUDE.md (design rule 4: context at every
// boundary).
//
// Name derivation: when foundry.yaml configures adapters.ai and --describe
// is given, entity names are enriched from the description. The derivation
// is deterministic (description words → type name guesses) — `fab new`
// never calls an external service.
func newNewCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "new",
		Short: "Scaffold layers, apps, pipelines, adapters, hooks, and retrievers.",
	}
	cmd.AddCommand(newNewLayerCmd(), newNewAppCmd(), newNewPipelineCmd(), newNewAdapterCmd(), newNewHookCmd(), newNewRetrieverCmd())
	return cmd
}

// ---------------------------------------------------------------------------
// shared helpers

// scaffold accumulates created files so the --json envelope can report them.
type scaffold struct {
	root    string
	created []string
}

// write writes body to path (relative to root), creating parents.
func (s *scaffold) write(rel, body string) error {
	p := filepath.Join(s.root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		return err
	}
	s.created = append(s.created, rel)
	return nil
}

// done emits the success envelope (or human lines).
func (s *scaffold) done(cmd *cobra.Command, what string) error {
	sort.Strings(s.created)
	if globalJSON {
		return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(map[string]any{
			"scaffold": what,
			"created":  s.created,
		}))
	}
	logx.Info("Scaffolded %s:", what)
	for _, f := range s.created {
		logx.Info("  %s", f)
	}
	return nil
}

// refuseExisting returns the structured already-exists failure for path.
func refuseExisting(cmd *cobra.Command, rel string) error {
	return failOrJSON(cmd, "ALREADY_EXISTS",
		fmt.Sprintf("%s already exists — refusing to overwrite", rel),
		&jsonout.Fix{Description: fmt.Sprintf("pick a different name, or remove %s first", rel)})
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// shortName strips the meta- prefix and kebab-cases to snake:
// "meta-marine-ais" → "marine_ais".
func shortName(name string) string {
	s := strings.TrimPrefix(name, "meta-")
	s = strings.ReplaceAll(s, "-", "_")
	if s == "" {
		s = "layer"
	}
	return s
}

// exported turns snake/kebab into CamelCase: "validate_mmsi" → "ValidateMmsi".
func exported(s string) string {
	parts := strings.FieldsFunc(s, func(r rune) bool { return r == '-' || r == '_' || r == ' ' })
	var b strings.Builder
	for _, p := range parts {
		b.WriteString(strings.ToUpper(p[:1]) + p[1:])
	}
	if b.Len() == 0 {
		return "X"
	}
	return b.String()
}

// singular naively strips a plural 's' ("vessels" → "vessel").
func singular(w string) string {
	if len(w) > 3 && strings.HasSuffix(w, "s") && !strings.HasSuffix(w, "ss") {
		return w[:len(w)-1]
	}
	return w
}

// typeNameFromLayer derives the example ObjectType name from the layer name:
// "meta-marine" → "Marine".
func typeNameFromLayer(name string) string {
	return exported(singular(shortName(name)))
}

// describeStopwords are words that never make good type names.
var describeStopwords = map[string]bool{
	"the": true, "and": true, "with": true, "for": true, "from": true,
	"that": true, "this": true, "into": true, "data": true, "providers": true,
	"provider": true, "service": true, "services": true, "tracking": true,
	"sync": true, "nightly": true, "self": true, "manage": true, "their": true,
	"layer": true, "system": true, "support": true, "based": true,
}

// deriveTypeNames is the deterministic stand-in for AI-assisted naming
// (elo_agentic.md §4): split the description into words, drop stopwords and
// non-letter tokens, singularize, TitleCase, dedupe. Never calls a service.
func deriveTypeNames(describe string, max int) []string {
	var out []string
	seen := map[string]bool{}
	for _, w := range strings.Fields(describe) {
		w = strings.ToLower(strings.Trim(w, ".,;:()\"'"))
		if len(w) < 4 || describeStopwords[w] {
			continue
		}
		clean := true
		for _, r := range w {
			if r < 'a' || r > 'z' {
				clean = false
				break
			}
		}
		if !clean {
			continue
		}
		name := exported(singular(w))
		if seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
		if len(out) >= max {
			break
		}
	}
	return out
}

// aiConfigured reports whether foundry.yaml selects an ai adapter.
func aiConfigured(root string) bool {
	m, err := foundry.LoadManifest(filepath.Join(root, foundry.ManifestFile))
	if err != nil {
		return false
	}
	return m.Spec.Adapters["ai"] != ""
}

func marshalYAML(v any) (string, error) {
	b, err := yaml.Marshal(v)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// ---------------------------------------------------------------------------
// fab new layer

func newNewLayerCmd() *cobra.Command {
	var describe string
	cmd := &cobra.Command{
		Use:   "layer <name>",
		Short: "Scaffold a local layer: manifest, schema, proto, service stub, infra, CLAUDE.md.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := findFoundryRoot()
			if err != nil {
				return err
			}
			name := args[0]
			rel := filepath.Join("layers", name)
			if exists(filepath.Join(root, rel)) {
				return refuseExisting(cmd, rel)
			}
			s := &scaffold{root: root}

			short := shortName(name)
			typeName := typeNameFromLayer(name)
			// AI-adapter-gated enrichment, derived deterministically (§4).
			if describe != "" && aiConfigured(root) {
				if names := deriveTypeNames(describe, 1); len(names) > 0 {
					typeName = names[0]
				}
			}

			// 1. layer.yaml — origin local, dependsOn meta-elo + meta-core.
			manifest := layer.Manifest{
				APIVersion: "fab/v1",
				Kind:       "Layer",
				Metadata:   layer.ManifestMeta{Name: name, Version: "0.1.0", Origin: layer.OriginLocal},
				Spec: layer.ManifestSpec{
					DependsOn: []layer.Dep{
						{Name: "meta-elo", Version: ">=1.0.0"},
						{Name: "meta-core", Version: ">=1.0.0"},
					},
					Provides: layer.Provides{
						Schema: &layer.ProvidesSchema{Objects: []string{typeName}},
						Services: []layer.ProvidesService{{
							Name:     typeName + "Service",
							Proto:    fmt.Sprintf("idl/proto/%s/v1/%s_service.proto", short, short),
							Language: "go",
						}},
						Tasks: &layer.ProvidesTasks{Justfile: "justfile", Namespace: short},
					},
				},
			}
			manifestYAML, err := marshalYAML(manifest)
			if err != nil {
				return err
			}
			if err := s.write(filepath.Join(rel, "layer.yaml"), manifestYAML); err != nil {
				return err
			}

			// 2. schema/objects — .gitkeep + one valid example ObjectType.
			if err := s.write(filepath.Join(rel, "schema", "objects", ".gitkeep"), ""); err != nil {
				return err
			}
			object := ontology.ObjectType{
				Header: ontology.Header{APIVersion: "fab/v1", Kind: ontology.KindObjectType,
					Metadata: ontology.Metadata{Name: typeName}},
				Spec: ontology.ObjectTypeSpec{
					PrimaryKey: "id",
					Properties: []ontology.Property{
						{Name: "id", Type: "string"},
						{Name: "name", Type: "string", EditPolicy: "user_wins"},
						{Name: "status", Type: "string", Values: []string{"active", "archived"}},
						{Name: "created_at", Type: "timestamp"},
						{Name: "updated_at", Type: "timestamp"},
					},
				},
			}
			objectYAML, err := marshalYAML(object)
			if err != nil {
				return err
			}
			if err := s.write(filepath.Join(rel, "schema", "objects", strings.ToLower(typeName)+".yaml"), objectYAML); err != nil {
				return err
			}

			// 3. idl/proto — valid proto3 service skeleton.
			if err := s.write(filepath.Join(rel, "idl", "proto", short, "v1", short+"_service.proto"),
				protoSkeleton(short, typeName)); err != nil {
				return err
			}

			// 4. packages/go — compiling service stub registering into
			// internal/service.Default (elo_services.md §6 entry-point analog).
			if err := s.write(filepath.Join(rel, "packages", "go", short+"_service", "service.go"),
				serviceStub(name, short, typeName)); err != nil {
				return err
			}

			// 5. justfile with a working sample recipe.
			just := fmt.Sprintf("# %s recipes — merged into gen/justfile by `fab sync` (elo_tasks.md §6)\n\n"+
				"# Validate this layer's schema against the active ontology\nvalidate:\n    fab schema validate\n", name)
			if err := s.write(filepath.Join(rel, "justfile"), just); err != nil {
				return err
			}

			// 6. pipelines/ placeholder dir.
			if err := s.write(filepath.Join(rel, "pipelines", ".gitkeep"), ""); err != nil {
				return err
			}

			// 7. infra — minimal valid Terraform module.
			if err := s.write(filepath.Join(rel, "infra", "main.tf"), terraformMain(name)); err != nil {
				return err
			}
			if err := s.write(filepath.Join(rel, "infra", "variables.tf"), terraformVariables()); err != nil {
				return err
			}

			// 8. CLAUDE.md — agent context at the layer boundary (§5).
			claude := agentic.ScaffoldLayerCLAUDEMD(name, describe, []string{"meta-elo", "meta-core"})
			if err := s.write(filepath.Join(rel, "CLAUDE.md"), claude); err != nil {
				return err
			}
			return s.done(cmd, "layer "+name)
		},
	}
	cmd.Flags().StringVar(&describe, "describe", "", "what the layer does — names are derived from it when adapters.ai is configured")
	return cmd
}

func protoSkeleton(short, typeName string) string {
	lower := strings.ToLower(typeName)
	return fmt.Sprintf(`syntax = "proto3";

package %[1]s.v1;

option go_package = "gen/go/%[1]s/v1;%[1]sv1";

// %[2]sService is the gRPC contract for the %[1]s layer.
// Extend it by adding rpcs here, then implement them in
// packages/go/%[1]s_service/ (see CLAUDE.md).
service %[2]sService {
  rpc Get%[2]s(Get%[2]sRequest) returns (Get%[2]sResponse);
  rpc List%[2]ss(List%[2]ssRequest) returns (List%[2]ssResponse);
}

message Get%[2]sRequest {
  string id = 1;
}

message Get%[2]sResponse {
  %[2]s %[3]s = 1;
}

message List%[2]ssRequest {
  int32 page_size = 1;
  string page_token = 2;
}

message List%[2]ssResponse {
  repeated %[2]s items = 1;
  string next_page_token = 2;
}

message %[2]s {
  string id = 1;
  string name = 2;
  string status = 3;
}
`, short, typeName, lower)
}

func serviceStub(layerName, short, typeName string) string {
	return fmt.Sprintf(`// Package %[1]sservice implements %[3]sService for the %[2]s layer.
//
// Scaffolded by `+"`fab new layer`"+` (elo_agentic.md §4). The init below
// registers into the process-local registry — the Go analog of the Python
// entry-point mechanism (elo_services.md §6). Assemblies that name
// "%[3]sService" will pick it up.
package %[1]sservice

import (
	"context"

	"github.com/fab-oss/foundry/internal/service"
)

// %[3]sService implements the contract from idl/proto/%[1]s/v1/%[1]s_service.proto.
type %[3]sService struct{}

// New%[3]sService returns a ready-to-register service instance.
func New%[3]sService() *%[3]sService { return &%[3]sService{} }

// Name is the gRPC service name from the proto contract.
func (*%[3]sService) Name() string { return "%[3]sService" }

// Layer is the owning layer.
func (*%[3]sService) Layer() string { return "%[2]s" }

// Register attaches this service to the assembly's server.
func (s *%[3]sService) Register(server service.Server) {
	server.RegisterService(s.Name(), s)
}

// Get%[3]s returns one %[3]s by id. Replace the placeholder lookup with OSDK
// reads once the layer's schema is published.
func (s *%[3]sService) Get%[3]s(ctx context.Context, id string) (map[string]any, error) {
	return map[string]any{"id": id, "status": "active"}, nil
}

func init() {
	service.Default.Register(New%[3]sService())
}
`, short, layerName, typeName)
}

func terraformMain(layerName string) string {
	return fmt.Sprintf(`# %s infrastructure module — scaffolded by fab new layer.
# Resources added here are provisioned per-environment by fab deploy.

terraform {
  required_version = ">= 1.5.0"
}
`, layerName)
}

func terraformVariables() string {
	return `variable "company" {
  type        = string
  description = "Company prefix used in resource names."
}

variable "environment" {
  type        = string
  description = "Deployment environment (dev | staging | prod)."
  default     = "dev"
}
`
}

// ---------------------------------------------------------------------------
// fab new app

func newNewAppCmd() *cobra.Command {
	var binds, describe string
	cmd := &cobra.Command{
		Use:   "app <name>",
		Short: "Scaffold an app: app.yaml with binds + resources, main.go, CLAUDE.md.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := findFoundryRoot()
			if err != nil {
				return err
			}
			name := args[0]
			rel := filepath.Join("apps", name)
			if exists(filepath.Join(root, rel)) {
				return refuseExisting(cmd, rel)
			}
			s := &scaffold{root: root}

			var reads []string
			for _, b := range strings.Split(binds, ",") {
				if b = strings.TrimSpace(b); b != "" {
					reads = append(reads, b)
				}
			}

			// Sensible default resources inferred from the description
			// (elo_apps.md §3): event/queue words → a queue; session/cache
			// words → a cache.
			resources := map[string]app.Resource{}
			lower := strings.ToLower(describe)
			if strings.Contains(lower, "event") || strings.Contains(lower, "queue") {
				resources["events"] = app.Resource{Type: "queue"}
			}
			if strings.Contains(lower, "session") || strings.Contains(lower, "cache") {
				resources["sessions"] = app.Resource{Type: "cache"}
			}
			if len(resources) == 0 {
				resources = nil
			}

			ontologyName := "default"
			if m, err := foundry.LoadManifest(filepath.Join(root, foundry.ManifestFile)); err == nil {
				ontologyName = m.Metadata.Name
			}
			manifest := app.Manifest{
				APIVersion: "fab/v1",
				Kind:       "App",
				Metadata:   app.ManifestMeta{Name: name},
				Spec: app.ManifestSpec{
					Language: "go",
					// Ontology binding placeholder: pinned by `fab build`
					// once a snapshot is published (elo_apps.md §3).
					Ontology:  &app.OntologyBinding{Name: ontologyName, Tag: "latest"},
					Binds:     &app.Binds{Reads: reads},
					Resources: resources,
				},
			}
			manifestYAML, err := marshalYAML(manifest)
			if err != nil {
				return err
			}
			if err := s.write(filepath.Join(rel, "app.yaml"), manifestYAML); err != nil {
				return err
			}

			mainGo := fmt.Sprintf(`// Command %[1]s is the %[1]s app entrypoint, scaffolded by `+"`fab new app`"+`.
//
// The app's only data surface is the OSDK generated from app.yaml binds
// (elo_apps.md §5d) — run `+"`fab build %[1]s`"+` to generate it, then replace
// the placeholder below with typed OSDK calls.
package main

import "fmt"

func main() {
	fmt.Println("%[1]s: scaffold running — generate the OSDK with `+"`fab build %[1]s`"+`")
}
`, name)
			if err := s.write(filepath.Join(rel, "src", "main.go"), mainGo); err != nil {
				return err
			}

			claude := agentic.ScaffoldAppCLAUDEMD(name, describe, reads, nil, nil)
			if err := s.write(filepath.Join(rel, "CLAUDE.md"), claude); err != nil {
				return err
			}
			return s.done(cmd, "app "+name)
		},
	}
	cmd.Flags().StringVar(&binds, "binds", "", "comma-separated ObjectTypes the app reads (e.g. \"Customer,Order\")")
	cmd.Flags().StringVar(&describe, "describe", "", "what the app does — default resources are inferred from it")
	return cmd
}

// ---------------------------------------------------------------------------
// fab new pipeline

// knownPipelineSources mirrors elo_pipelines.md §4.
var knownPipelineSources = map[string]bool{
	"database": true, "rest-api": true, "kafka": true, "sqs": true,
	"s3": true, "webhook": true, "grpc": true, "ai": true, "ontology": true,
}

func newNewPipelineCmd() *cobra.Command {
	var source, target string
	cmd := &cobra.Command{
		Use:   "pipeline <name>",
		Short: "Scaffold a pipeline YAML with a mapping stub derived from the target type.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := findFoundryRoot()
			if err != nil {
				return err
			}
			name := args[0]
			if !knownPipelineSources[source] {
				keys := make([]string, 0, len(knownPipelineSources))
				for k := range knownPipelineSources {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				return failOrJSON(cmd, "UNKNOWN_SOURCE_TYPE",
					fmt.Sprintf("source type %q is not a built-in pipeline source", source),
					&jsonout.Fix{Description: "use one of: " + strings.Join(keys, ", ")})
			}
			if target == "" {
				return failOrJSON(cmd, "MISSING_TARGET", "pipeline needs a --target ObjectType",
					&jsonout.Fix{Command: fmt.Sprintf("fab new pipeline %s --source %s --target <ObjectType>", name, source)})
			}
			rel := filepath.Join("pipelines", name+".yaml")
			if exists(filepath.Join(root, rel)) {
				return refuseExisting(cmd, rel)
			}
			s := &scaffold{root: root}

			// Mapping stub from the target type's properties when the type
			// resolves from any schema/ directory in the foundry.
			mapping := map[string]string{"id": "source.id"}
			if props := lookupTypeProperties(root, target); len(props) > 0 {
				mapping = map[string]string{}
				for _, p := range props {
					mapping[p] = "source." + p
				}
			}

			p := ontology.Pipeline{
				Header: ontology.Header{APIVersion: "fab/v1", Kind: ontology.KindPipeline,
					Metadata: ontology.Metadata{Name: name, Layer: "app"}},
				Spec: ontology.PipelineSpec{
					Trigger: ontology.PipelineTrigger{OnDemand: true},
					Source: ontology.PipelineSource{
						Adapter:    source,
						Connection: "configure-in-foundry-yaml",
					},
					Target: ontology.PipelineTarget{ObjectType: target, Mapping: mapping},
					Mode:   "upsert",
					// respect: user edits survive re-syncs (elo_pipelines.md §2).
					EditPolicy: "respect",
				},
			}
			pipelineYAML, err := marshalYAML(p)
			if err != nil {
				return err
			}
			if err := s.write(rel, pipelineYAML); err != nil {
				return err
			}

			// CLAUDE.md for the pipelines boundary — created once.
			claudePath := filepath.Join(root, "pipelines", "CLAUDE.md")
			if !exists(claudePath) {
				body := "# pipelines\n\nDeclarative data ingestion (elo_pipelines.md). Each YAML names a\n" +
					"source adapter, a target ObjectType, and a property mapping — the\nruntime owns sync, edit merging, and audit.\n\n" +
					"## Do not\n\n- Write custom ETL code for built-in source types.\n- Set editPolicy: overwrite without checking user_wins properties.\n"
				if err := s.write(filepath.Join("pipelines", "CLAUDE.md"), body); err != nil {
					return err
				}
			}
			return s.done(cmd, "pipeline "+name)
		},
	}
	cmd.Flags().StringVar(&source, "source", "", "source adapter type (database | rest-api | kafka | sqs | s3 | webhook | grpc | ai | ontology)")
	cmd.Flags().StringVar(&target, "target", "", "target ObjectType")
	_ = cmd.MarkFlagRequired("source")
	_ = cmd.MarkFlagRequired("target")
	return cmd
}

// lookupTypeProperties finds the named ObjectType in the foundry's schema
// directories (root schema/ and every layers/*/schema) and returns its
// property names.
func lookupTypeProperties(root, typeName string) []string {
	dirs := []string{filepath.Join(root, "schema")}
	if entries, err := os.ReadDir(filepath.Join(root, "layers")); err == nil {
		for _, e := range entries {
			dirs = append(dirs, filepath.Join(root, "layers", e.Name(), "schema"))
		}
	}
	for _, dir := range dirs {
		if !exists(dir) {
			continue
		}
		l, err := ontology.LoadDir(dir)
		if err != nil {
			continue // a broken schema dir must not block scaffolding
		}
		for _, ot := range l.ObjectTypes {
			if ot.Metadata.Name == typeName {
				props := make([]string, 0, len(ot.Spec.Properties))
				for _, p := range ot.Spec.Properties {
					props = append(props, p.Name)
				}
				return props
			}
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// fab new adapter

// facadeTemplate carries the generation data for one facade.
type facadeTemplate struct {
	constName string // e.g. "FacadeQueue"
	iface     string // e.g. "QueueFacade"
	methods   string // method stubs; %[1]s = Go type name
}

// facadeTemplates maps facade → codegen data. Method stubs return the
// structured NotImplementedError from pkg/adapter until the FDE fills them
// in (elo_adapters.md §8).
var facadeTemplates = map[string]facadeTemplate{
	"queue": {"FacadeQueue", "QueueFacade", `
func (a *%[1]s) Publish(ctx context.Context, queue string, message []byte, attributes map[string]string) (string, error) {
	return "", a.notImplemented("Publish")
}

func (a *%[1]s) Subscribe(ctx context.Context, queue string, handler adapter.QueueHandler, opts adapter.SubscribeOptions) error {
	return a.notImplemented("Subscribe")
}

func (a *%[1]s) CreateQueue(ctx context.Context, name string, config adapter.QueueConfig) error {
	return a.notImplemented("CreateQueue")
}

func (a *%[1]s) DeleteQueue(ctx context.Context, name string) error {
	return a.notImplemented("DeleteQueue")
}
`},
	"storage": {"FacadeStorage", "StorageFacade", `
func (a *%[1]s) Put(ctx context.Context, key string, body []byte, contentType string) (string, error) {
	return "", a.notImplemented("Put")
}

func (a *%[1]s) Get(ctx context.Context, key string) ([]byte, error) {
	return nil, a.notImplemented("Get")
}

func (a *%[1]s) Delete(ctx context.Context, key string) error {
	return a.notImplemented("Delete")
}

func (a *%[1]s) URL(ctx context.Context, key string, ttl int) (string, error) {
	return "", a.notImplemented("URL")
}
`},
	"secrets": {"FacadeSecrets", "SecretsFacade", `
func (a *%[1]s) GetSecret(ctx context.Context, ref string) (string, error) {
	return "", a.notImplemented("GetSecret")
}

func (a *%[1]s) SetSecret(ctx context.Context, ref, value string) error {
	return a.notImplemented("SetSecret")
}
`},
	"auth": {"FacadeAuth", "AuthFacade", `
func (a *%[1]s) VerifyToken(ctx context.Context, token string) (*adapter.AuthIdentity, error) {
	return nil, a.notImplemented("VerifyToken")
}

func (a *%[1]s) IssueToken(ctx context.Context, userID string, ttlSeconds int) (string, error) {
	return "", a.notImplemented("IssueToken")
}
`},
	"database": {"FacadeDatabase", "DatabaseFacade", `
// DSN returns the connection string once the adapter is implemented.
func (a *%[1]s) DSN() string { return a.cfg.Get("dsn", "") }

func (a *%[1]s) Ping(ctx context.Context) error {
	return a.notImplemented("Ping")
}

func (a *%[1]s) Exec(ctx context.Context, sql string, args ...any) error {
	return a.notImplemented("Exec")
}

func (a *%[1]s) Query(ctx context.Context, sql string, args ...any) ([]map[string]any, error) {
	return nil, a.notImplemented("Query")
}
`},
	"ai": {"FacadeAI", "AIFacade", `
func (a *%[1]s) Generate(ctx context.Context, prompt string, opts adapter.AIOptions) (string, error) {
	return "", a.notImplemented("Generate")
}
`},
	"email": {"FacadeEmail", "EmailFacade", `
func (a *%[1]s) Send(ctx context.Context, msg adapter.Email) (string, error) {
	return "", a.notImplemented("Send")
}
`},
	"cache": {"FacadeCache", "CacheFacade", `
func (a *%[1]s) Get(ctx context.Context, key string) ([]byte, bool, error) {
	return nil, false, a.notImplemented("Get")
}

func (a *%[1]s) Set(ctx context.Context, key string, value []byte, ttlSeconds int) error {
	return a.notImplemented("Set")
}

func (a *%[1]s) Delete(ctx context.Context, key string) error {
	return a.notImplemented("Delete")
}
`},
	"billing": {"FacadeBilling", "BillingFacade", `
func (a *%[1]s) CreateCustomer(ctx context.Context, email string) (string, error) {
	return "", a.notImplemented("CreateCustomer")
}

func (a *%[1]s) Subscribe(ctx context.Context, customerID, plan string) (string, error) {
	return "", a.notImplemented("Subscribe")
}

func (a *%[1]s) CancelSubscription(ctx context.Context, subscriptionID string) error {
	return a.notImplemented("CancelSubscription")
}

func (a *%[1]s) CreateInvoice(ctx context.Context, customerID string, amountCents int, currency string) (string, error) {
	return "", a.notImplemented("CreateInvoice")
}
`},
	"compute": {"FacadeCompute", "ComputeFacade", `
func (a *%[1]s) Deploy(ctx context.Context, w adapter.Workload) error {
	return a.notImplemented("Deploy")
}

func (a *%[1]s) Scale(ctx context.Context, name string, replicas int) error {
	return a.notImplemented("Scale")
}

func (a *%[1]s) Destroy(ctx context.Context, name string) error {
	return a.notImplemented("Destroy")
}

func (a *%[1]s) Status(ctx context.Context, name string) (string, error) {
	return "", a.notImplemented("Status")
}
`},
	"task-runner": {"FacadeTaskRunner", "TaskRunnerFacade", `
func (a *%[1]s) Run(ctx context.Context, recipe string, args []string) (string, error) {
	return "", a.notImplemented("Run")
}

func (a *%[1]s) List(ctx context.Context) ([]string, error) {
	return nil, a.notImplemented("List")
}
`},
}

func newNewAdapterCmd() *cobra.Command {
	var facade string
	cmd := &cobra.Command{
		Use:   "adapter <layer> <name>",
		Short: "Scaffold a facade adapter package inside a layer and register it in layer.yaml.",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := findFoundryRoot()
			if err != nil {
				return err
			}
			layerName, name := args[0], args[1]
			tpl, ok := facadeTemplates[facade]
			if !ok {
				keys := make([]string, 0, len(facadeTemplates))
				for k := range facadeTemplates {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				return failOrJSON(cmd, "UNKNOWN_FACADE",
					fmt.Sprintf("facade %q has no scaffold template", facade),
					&jsonout.Fix{Description: "use one of: " + strings.Join(keys, ", ")})
			}
			layerDir := filepath.Join(root, "layers", layerName)
			if !exists(filepath.Join(layerDir, "layer.yaml")) {
				return failOrJSON(cmd, "LAYER_NOT_FOUND",
					fmt.Sprintf("layer %q has no layer.yaml under layers/", layerName),
					&jsonout.Fix{Command: "fab new layer " + layerName})
			}
			rel := filepath.Join("layers", layerName, "packages", "go", "adapter_"+strings.ReplaceAll(name, "-", "_"))
			if exists(filepath.Join(root, rel)) {
				return refuseExisting(cmd, rel)
			}
			s := &scaffold{root: root}

			typeName := exported(name) + "Adapter"
			pkg := "adapter" + strings.ToLower(strings.NewReplacer("-", "", "_", "").Replace(name))

			if err := s.write(filepath.Join(rel, "adapter.go"), adapterStub(pkg, name, facade, typeName, tpl)); err != nil {
				return err
			}
			if err := s.write(filepath.Join(rel, "adapter_test.go"), adapterStubTest(pkg, name, facade, typeName, tpl)); err != nil {
				return err
			}
			claude := fmt.Sprintf("# adapter_%s\n\nImplements the `%s` facade for provider %q (elo_adapters.md §8).\n\n"+
				"## Contract\n\nAll methods of `adapter.%s` in pkg/adapter. The stub returns\nstructured not-implemented errors — replace each method body.\n\n"+
				"## Config\n\nInjected from foundry.yaml `adapters.%s_config`. Secret values use\n`ssm://` style references; they arrive dereferenced (design rule 4).\n\n"+
				"## Do not\n\n- Read environment variables directly — config is injected.\n- Call the secrets adapter — references resolve before construction.\n",
				name, facade, name, tpl.iface, facade)
			if err := s.write(filepath.Join(rel, "CLAUDE.md"), claude); err != nil {
				return err
			}

			// Register the implementation in layer.yaml provides.adapters
			// (elo_adapters.md §8 step 3 — fab new adapter handles this).
			if err := appendAdapterToLayerYAML(layerDir, facade, name); err != nil {
				return err
			}
			s.created = append(s.created, filepath.Join("layers", layerName, "layer.yaml"))
			return s.done(cmd, fmt.Sprintf("adapter %s/%s (%s)", layerName, name, facade))
		},
	}
	cmd.Flags().StringVar(&facade, "facade", "", "facade the adapter implements (queue, storage, ai, ...)")
	_ = cmd.MarkFlagRequired("facade")
	return cmd
}

func adapterStub(pkg, name, facade, typeName string, tpl facadeTemplate) string {
	header := fmt.Sprintf(`// Package %[1]s implements the %[3]s facade for provider %[2]q.
//
// Scaffolded by `+"`fab new adapter`"+` (elo_adapters.md §8). Every method
// returns a structured not-implemented error until filled in; the package
// already registers itself, so foundry.yaml can select it immediately and
// failures surface at startup, not first call (A10).
package %[1]s

import (
	"context"

	"github.com/fab-oss/foundry/pkg/adapter"
)

// %[4]s implements adapter.%[5]s.
type %[4]s struct {
	cfg adapter.Config
}

// New builds the adapter from injected config (elo_adapters.md §7). Read
// required keys with cfg.Require here so misconfiguration fails at startup.
func New(cfg adapter.Config) (adapter.Adapter, error) {
	return &%[4]s{cfg: cfg}, nil
}

// Facade returns the contract this adapter implements.
func (*%[4]s) Facade() adapter.Facade { return adapter.%[6]s }

// Name is the foundry.yaml selection key.
func (*%[4]s) Name() string { return %[2]q }

func (a *%[4]s) notImplemented(method string) error {
	return &adapter.NotImplementedError{Facade: adapter.%[6]s, Adapter: %[2]q, Method: method}
}
`, pkg, name, facade, typeName, tpl.iface, tpl.constName)
	methods := fmt.Sprintf(tpl.methods, typeName)
	footer := fmt.Sprintf(`
func init() {
	adapter.Default().Register(adapter.%s, %q, New)
}
`, tpl.constName, name)
	return header + methods + footer
}

func adapterStubTest(pkg, name, facade, typeName string, tpl facadeTemplate) string {
	return fmt.Sprintf(`package %[1]s

import (
	"testing"

	"github.com/fab-oss/foundry/pkg/adapter"
)

// Compile-time proof the scaffold satisfies its facade contract
// (elo_adapters.md §1: adapters implement the facade structurally).
var _ adapter.%[2]s = (*%[3]s)(nil)

func TestAdapterIdentity(t *testing.T) {
	a, err := New(adapter.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(a.Facade()), %[5]q; got != want {
		t.Errorf("facade = %%q, want %%q", got, want)
	}
	if a.Name() != %[6]q {
		t.Errorf("name = %%q", a.Name())
	}
}
`, pkg, tpl.iface, typeName, tpl.constName, facade, name)
}

// appendAdapterToLayerYAML adds name to the layer's provides.adapters entry
// for facade (appending a new entry when the facade is absent).
func appendAdapterToLayerYAML(layerDir, facade, name string) error {
	m, err := layer.LoadFromLayerDir(layerDir)
	if err != nil {
		return err
	}
	found := false
	for i := range m.Spec.Provides.Adapters {
		if m.Spec.Provides.Adapters[i].Facade == facade {
			if !containsName(m.Spec.Provides.Adapters[i].Implementations, name) {
				m.Spec.Provides.Adapters[i].Implementations = append(m.Spec.Provides.Adapters[i].Implementations, name)
			}
			found = true
			break
		}
	}
	if !found {
		m.Spec.Provides.Adapters = append(m.Spec.Provides.Adapters, layer.ProvidesAdapter{
			Facade:          facade,
			Implementations: []string{name},
		})
	}
	out, err := yaml.Marshal(m)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(layerDir, layer.ManifestFile), out, 0o644)
}

// ---------------------------------------------------------------------------
// fab new hook

// hookContexts maps hook type → the typed context from internal/hook.
var hookContexts = map[string]string{
	"pre-action":        "hook.PreActionContext",
	"post-action":       "hook.PostActionContext",
	"on-object-updated": "hook.ObjectUpdatedContext",
	"on-event":          "hook.EventContext",
}

func newNewHookCmd() *cobra.Command {
	var hookType, layerName, targetAction, targetObject, targetEvent string
	cmd := &cobra.Command{
		Use:   "hook <name>",
		Short: "Scaffold a hook: schema/hooks/<name>.yaml + a Go handler stub.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := findFoundryRoot()
			if err != nil {
				return err
			}
			name := args[0]
			if _, ok := hookContexts[hookType]; !ok {
				return failOrJSON(cmd, "UNKNOWN_HOOK_TYPE",
					fmt.Sprintf("hook type %q is not one of the four kinds", hookType),
					&jsonout.Fix{Description: "use pre-action | post-action | on-object-updated | on-event"})
			}
			// Each hook type binds to exactly one target flavor (elo_hooks.md §3).
			switch hookType {
			case "pre-action", "post-action":
				if targetAction == "" {
					return failOrJSON(cmd, "MISSING_TARGET", hookType+" hooks need --target-action",
						&jsonout.Fix{Command: fmt.Sprintf("fab new hook %s --layer %s --type %s --target-action <Action>", name, layerName, hookType)})
				}
			case "on-object-updated":
				if targetObject == "" {
					return failOrJSON(cmd, "MISSING_TARGET", "on-object-updated hooks need --target-object",
						&jsonout.Fix{Command: fmt.Sprintf("fab new hook %s --layer %s --type on-object-updated --target-object <ObjectType>", name, layerName)})
				}
			case "on-event":
				if targetEvent == "" {
					return failOrJSON(cmd, "MISSING_TARGET", "on-event hooks need --target-event",
						&jsonout.Fix{Command: fmt.Sprintf("fab new hook %s --layer %s --type on-event --target-event <Event>", name, layerName)})
				}
			}
			layerDir := filepath.Join(root, "layers", layerName)
			if !exists(filepath.Join(layerDir, "layer.yaml")) {
				return failOrJSON(cmd, "LAYER_NOT_FOUND",
					fmt.Sprintf("layer %q has no layer.yaml under layers/", layerName),
					&jsonout.Fix{Command: "fab new layer " + layerName})
			}
			yamlRel := filepath.Join("layers", layerName, "schema", "hooks", name+".yaml")
			goRel := filepath.Join("layers", layerName, "packages", "go", "hooks", name+".go")
			for _, rel := range []string{yamlRel, goRel} {
				if exists(filepath.Join(root, rel)) {
					return refuseExisting(cmd, rel)
				}
			}
			s := &scaffold{root: root}
			funcName := exported(name)

			h := ontology.Hook{
				Header: ontology.Header{APIVersion: "fab/v1", Kind: ontology.KindHook,
					Metadata: ontology.Metadata{Name: name, Layer: layerName}},
				Spec: ontology.HookSpec{
					Type: hookType,
					Target: ontology.HookTarget{
						Layer:      layerName,
						Action:     targetAction,
						ObjectType: targetObject,
						Event:      targetEvent,
					},
					Implementation: ontology.FunctionImpl{
						Language:   "go",
						Entrypoint: "packages/go/hooks:" + funcName,
					},
				},
			}
			if hookType == "pre-action" {
				h.Spec.OnAbort = &ontology.HookAbortSpec{
					ErrorCode: strings.ToUpper(strings.ReplaceAll(name, "-", "_")),
					Message:   fmt.Sprintf("%s rejected the action", name),
				}
			}
			hookYAML, err := marshalYAML(h)
			if err != nil {
				return err
			}
			if err := s.write(yamlRel, hookYAML); err != nil {
				return err
			}

			if err := s.write(goRel, hookGoStub(layerName, name, hookType, funcName)); err != nil {
				return err
			}

			claudePath := filepath.Join(root, "layers", layerName, "packages", "go", "hooks", "CLAUDE.md")
			if !exists(claudePath) {
				body := fmt.Sprintf("# %s hooks\n\nHandlers for the hooks declared in schema/hooks/ (elo_hooks.md).\n\n"+
					"## Rules\n\n- pre-action handlers are read-only; reject with *hook.Abort.\n"+
					"- post-action handlers share the action's transaction — errors roll it back.\n"+
					"- async handlers (on-object-updated, on-event) are retried; never roll back the trigger.\n", layerName)
				if err := s.write(filepath.Join("layers", layerName, "packages", "go", "hooks", "CLAUDE.md"), body); err != nil {
					return err
				}
			}
			return s.done(cmd, fmt.Sprintf("hook %s (%s)", name, hookType))
		},
	}
	cmd.Flags().StringVar(&hookType, "type", "", "hook type: pre-action | post-action | on-object-updated | on-event")
	cmd.Flags().StringVar(&layerName, "layer", "", "layer that owns the hook")
	cmd.Flags().StringVar(&targetAction, "target-action", "", "action to intercept (pre/post-action)")
	cmd.Flags().StringVar(&targetObject, "target-object", "", "ObjectType to watch (on-object-updated)")
	cmd.Flags().StringVar(&targetEvent, "target-event", "", "domain event to handle (on-event)")
	_ = cmd.MarkFlagRequired("type")
	_ = cmd.MarkFlagRequired("layer")
	return cmd
}

func hookGoStub(layerName, name, hookType, funcName string) string {
	ctxType := hookContexts[hookType]
	var body string
	switch hookType {
	case "pre-action":
		body = `	// Inspect hctx.ActionParams and reject invalid input with a
	// structured abort, e.g.:
	//   return &hook.Abort{ErrorCode: "INVALID_INPUT", Message: "..."}
	// Returning nil lets the action proceed.
	return nil`
	case "post-action":
		body = `	// The action committed; hctx.OSDK writes share its transaction.
	// Returning an error rolls the action back (elo_hooks.md §7).
	return nil`
	case "on-object-updated":
		body = `	// hctx.ChangedProperties carries the {old, new} diff. This handler
	// runs async — failures are retried and never roll back the write.
	return nil`
	default: // on-event
		body = `	// hctx.Payload carries the event body. Async semantics: retried on
	// failure, never rolls back the publisher.
	return nil`
	}
	return fmt.Sprintf(`// Package hooks holds %[1]s's hook handlers (elo_hooks.md).
//
// %[4]s implements the %[3]s hook declared in
// schema/hooks/%[2]s.yaml — the runtime wires it via the entrypoint there.
package hooks

import (
	"context"

	"github.com/fab-oss/foundry/internal/hook"
)

// %[4]s handles the %[3]s trigger.
func %[4]s(ctx context.Context, hctx %[5]s) error {
%[6]s
}
`, layerName, name, hookType, funcName, ctxType, body)
}
