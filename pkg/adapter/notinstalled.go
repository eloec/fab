package adapter

import "fmt"

// This file registers placeholder factories for every provider from the
// elo_adapters.md §2 table whose implementation needs a vendor SDK that is
// not part of this dependency-free build. They show up in
// `fab adapter available` (so the FDE can see the full menu) and are valid
// foundry.yaml selections; constructing them yields a NotInstalledError that
// names the facade and explains how to add the implementation.

func init() {
	type stub struct {
		facade Facade
		owner  string // layer that owns the facade (elo_adapters.md §2)
		names  []string
	}
	stubs := []stub{
		{FacadeAuth, "meta-auth", []string{"auth0", "okta"}},
		{FacadeBilling, "meta-billing", []string{"stripe", "recurly"}},
		{FacadeEmail, "meta-comms", []string{"ses", "sendgrid", "mailgun"}},
		{FacadeQueue, "meta-events", []string{"sqs", "rabbitmq", "kafka", "pubsub", "eventbridge", "localstack-sqs"}},
		{FacadeCache, "meta-data", []string{"elasticache", "redis", "memcached", "local-redis"}},
		{FacadeStorage, "meta-storage", []string{"s3", "gcs", "azure-blob", "minio"}},
		{FacadeSecrets, "meta-core", []string{"ssm", "vault", "gcp-secrets"}},
		{FacadeDatabase, "meta-data", []string{"rds-postgres", "aurora", "supabase", "cloudsql"}},
		{FacadeCompute, "meta-compute", []string{"kubernetes", "ecs", "cloud-run"}},
		{FacadeAI, "meta-ai", []string{"anthropic", "openai", "bedrock", "ollama"}},
		{FacadeTaskRunner, "meta-devops", []string{"invoke", "make"}},
	}
	for _, s := range stubs {
		for _, name := range s.names {
			hint := fmt.Sprintf(
				"scaffold it with `fab new adapter %s %s --facade %s`, implement the %s facade, and rebuild fab (elo_adapters.md §8)",
				s.owner, name, s.facade, s.facade)
			Default().RegisterNotInstalled(s.facade, name, hint)
		}
	}
}
