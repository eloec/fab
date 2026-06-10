# fab

FAB is a composable software-stack framework — Yocto for SaaS. A company
declares its stack in `foundry.yaml`, composes domain layers (`meta-*`) into a
versioned ontology, and gets generated infrastructure, typed OSDKs, and
deployable assemblies. The design docs live in `.claude/plans/genesis/`.

This repo is the framework: the `fab` CLI (Go), the ELO runtime, and the
official layer bundle.

## Layout

```
cmd/fab/            CLI entry point
internal/           CLI, compiler, layer resolution, engines, generators
pkg/elo/            ELO runtime: object store, ObjectSet engine, actions, OAG
pkg/osdk/runtime    support library generated OSDKs link against
pkg/adapter/        facade/adapter system (auth, queue, ai, embedding, ...)
bundle/layers/      official meta-* layer bundle
.claude/plans/      the genesis design docs this implements
```

## Quick start

```bash
go build -o fab ./cmd/fab
./fab init acme && cd acme
fab sync
fab schema validate
fab schema publish --version 1.0.0
fab osdk generate --all
```

OAG (Ontology-Augmented Generation, `elo_oag.md`):

```bash
fab layer add meta-oag
fab oag embed Customer --all
fab oag retriever test find_accounts --query "churn-risk logistics accounts"
fab oag doctor --assert-current
```

## Tests

```bash
go test ./...
```

The suite includes an end-to-end test that generates an OSDK into a fresh
consumer module, compiles it with the real toolchain, and runs it
(`internal/osdk/e2e_test.go`), and a CLI-level OAG workflow test
(`internal/integration/oag_e2e_test.go`).
