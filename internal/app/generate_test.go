package app_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fab-oss/foundry/internal/app"
)

// allAdapters mirrors a fully populated foundry.yaml adapters map.
var allAdapters = map[string]string{
	"queue":    "sqs",
	"cache":    "elasticache",
	"storage":  "s3",
	"database": "rds-postgres",
	"secrets":  "ssm",
	"compute":  "kubernetes",
	"registry": "ecr",
	"cdn":      "cloudfront",
}

// TestTerraformTemplatesPerResourceType covers elo_apps.md §5a — every
// KnownResourceType renders a concrete Terraform body.
func TestTerraformTemplatesPerResourceType(t *testing.T) {
	cases := []struct {
		resType string
		want    []string
	}{
		{"queue", []string{`resource "aws_sqs_queue" "portal_res_1"`, "visibility_timeout_seconds"}},
		{"storage", []string{`resource "aws_s3_bucket" "portal_res_1"`, "${var.company}-portal-res-1-${var.environment}"}},
		{"cache", []string{`resource "aws_elasticache_cluster" "portal_res_1"`, `engine          = "redis"`}},
		{"database", []string{`resource "aws_db_instance" "portal_res_1"`, `engine            = "postgres"`}},
		{"secrets", []string{`resource "aws_ssm_parameter" "portal_res_1"`, "PLACEHOLDER_SET_AT_DEPLOY", "ignore_changes = [value]"}},
		{"cdn", []string{`resource "aws_cloudfront_distribution" "portal_res_1"`, "default_cache_behavior"}},
		{"registry", []string{`resource "aws_ecr_repository" "portal_res_1"`, "IMMUTABLE"}},
		{"compute", []string{"provisioned via the generated Kubernetes manifests"}},
	}
	for _, tc := range cases {
		t.Run(tc.resType, func(t *testing.T) {
			root := t.TempDir()
			m := &app.Manifest{
				APIVersion: "fab/v1", Kind: "App",
				Metadata: app.ManifestMeta{Name: "portal"},
				Spec: app.ManifestSpec{
					Resources: map[string]app.Resource{"res-1": {Type: tc.resType}},
				},
			}
			g := app.Generator{Root: root, BSP: "aws", Adapters: allAdapters}
			if err := g.Generate(m); err != nil {
				t.Fatal(err)
			}
			tf, err := os.ReadFile(filepath.Join(root, "infra/apps/portal/res-1.tf"))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(tf), "GENERATED") {
				t.Errorf("missing GENERATED header:\n%s", tf)
			}
			for _, want := range tc.want {
				if !strings.Contains(string(tf), want) {
					t.Errorf("res-1.tf missing %q:\n%s", want, tf)
				}
			}
		})
	}
}

// TestIAMDerivedFromDeclaredResources covers A8: iam.tf statements come from
// the app's declared resources only.
func TestIAMDerivedFromDeclaredResources(t *testing.T) {
	root := t.TempDir()
	m := &app.Manifest{
		APIVersion: "fab/v1", Kind: "App",
		Metadata: app.ManifestMeta{Name: "portal"},
		Spec: app.ManifestSpec{
			Resources: map[string]app.Resource{
				"order-events": {Type: "queue"},
				"uploads":      {Type: "storage"},
			},
		},
	}
	g := app.Generator{Root: root, BSP: "aws", Adapters: allAdapters}
	if err := g.Generate(m); err != nil {
		t.Fatal(err)
	}
	iam, err := os.ReadFile(filepath.Join(root, "infra/apps/portal/iam.tf"))
	if err != nil {
		t.Fatal(err)
	}
	body := string(iam)
	for _, want := range []string{
		`resource "aws_iam_role" "portal"`,
		`resource "aws_iam_role_policy" "portal"`,
		`"sqs:SendMessage"`, `"sqs:ReceiveMessage"`,
		"aws_sqs_queue.portal_order_events.arn",
		`"s3:GetObject"`, `"s3:PutObject"`,
		"aws_s3_bucket.portal_uploads.arn",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("iam.tf missing %q", want)
		}
	}
	// Least privilege: no statements for resources the app did not declare.
	for _, reject := range []string{"rds-db:connect", "ssm:GetParameter", "elasticache:"} {
		if strings.Contains(body, reject) {
			t.Errorf("iam.tf grants undeclared permission %q:\n%s", reject, body)
		}
	}
}

func portalManifest() *app.Manifest {
	return &app.Manifest{
		APIVersion: "fab/v1", Kind: "App",
		Metadata: app.ManifestMeta{Name: "portal"},
		Spec: app.ManifestSpec{
			Resources: map[string]app.Resource{
				"order-events": {Type: "queue"},
				"uploads":      {Type: "storage"},
			},
			Compute: &app.ComputeSpec{
				Replicas:  &app.Replicas{Min: 2, Max: 10},
				Autoscale: &app.AutoscaleSpec{Metric: "cpu", Target: 70},
				Ports: []app.PortSpec{
					{Name: "grpc", Port: 50051},
					{Name: "http", Port: 8080},
				},
			},
		},
	}
}

// TestKubernetesManifests covers elo_apps.md §5b: hpa, secrets, ingress, and
// the env wiring in deployment.yaml.
func TestKubernetesManifests(t *testing.T) {
	root := t.TempDir()
	g := app.Generator{Root: root, BSP: "aws", Adapters: allAdapters, Env: "staging"}
	if err := g.Generate(portalManifest()); err != nil {
		t.Fatal(err)
	}
	read := func(name string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(root, "infra/k8s/apps/portal", name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	cases := []struct {
		file string
		want []string
	}{
		{"hpa.yaml", []string{"apiVersion: autoscaling/v2", "kind: HorizontalPodAutoscaler", "minReplicas: 2", "maxReplicas: 10", "averageUtilization: 70", "name: cpu"}},
		{"secrets.yaml", []string{"kind: Secret", "name: portal-env", "QUEUE_ORDER_EVENTS_URL: INJECTED_AT_DEPLOY", "STORAGE_UPLOADS_BUCKET: INJECTED_AT_DEPLOY", "STORAGE_UPLOADS_REGION: INJECTED_AT_DEPLOY"}},
		{"ingress.yaml", []string{"apiVersion: networking.k8s.io/v1", "kind: Ingress", "host: portal.staging.example.com", "number: 8080"}},
		{"deployment.yaml", []string{"replicas: 2", "name: QUEUE_ORDER_EVENTS_URL", "secretKeyRef: { name: portal-env, key: QUEUE_ORDER_EVENTS_URL }"}},
	}
	for _, tc := range cases {
		t.Run(tc.file, func(t *testing.T) {
			body := read(tc.file)
			for _, want := range tc.want {
				if !strings.Contains(body, want) {
					t.Errorf("%s missing %q:\n%s", tc.file, want, body)
				}
			}
		})
	}
}

// TestIngressOnlyWithHTTPPort: no http port → no ingress.yaml.
func TestIngressOnlyWithHTTPPort(t *testing.T) {
	root := t.TempDir()
	m := portalManifest()
	m.Spec.Compute.Ports = []app.PortSpec{{Name: "grpc", Port: 50051}}
	g := app.Generator{Root: root, BSP: "aws", Adapters: allAdapters}
	if err := g.Generate(m); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "infra/k8s/apps/portal/ingress.yaml")); !os.IsNotExist(err) {
		t.Errorf("ingress.yaml should not exist without an http port (err=%v)", err)
	}
}

// TestHPAOnlyWithAutoscale: no autoscale block → no hpa.yaml.
func TestHPAOnlyWithAutoscale(t *testing.T) {
	root := t.TempDir()
	m := portalManifest()
	m.Spec.Compute.Autoscale = nil
	g := app.Generator{Root: root, BSP: "aws", Adapters: allAdapters}
	if err := g.Generate(m); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "infra/k8s/apps/portal/hpa.yaml")); !os.IsNotExist(err) {
		t.Errorf("hpa.yaml should not exist without an autoscale spec (err=%v)", err)
	}
}
