package pipeline_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/fab-oss/foundry/internal/ontology"
	"github.com/fab-oss/foundry/internal/pipeline"
)

func streamPipeline(name string) *ontology.Pipeline {
	return &ontology.Pipeline{
		Header: ontology.Header{APIVersion: "fab/v1", Kind: ontology.KindPipeline, Metadata: ontology.Metadata{Name: name}},
		Spec: ontology.PipelineSpec{
			Trigger: ontology.PipelineTrigger{Streaming: &ontology.PipelineStreaming{
				Source: "stripe_events", ConsumerGroup: "elo-payments", Delivery: "exactly_once",
			}},
			Target: ontology.PipelineTarget{ObjectType: "Payment"},
			Mode:   "upsert",
		},
	}
}

func rawEvent(offset, body string) pipeline.Event {
	return pipeline.Event{Offset: offset, Raw: []byte(body)}
}

func TestStreamRunnerCommitsAndCheckpointsThenResumes(t *testing.T) {
	checkpoints := pipeline.NewMemoryCheckpoints()
	sink := pipeline.NewMemorySink()
	txn := &pipeline.MemoryTxnSink{Sink: sink, Checkpoints: checkpoints}
	p := streamPipeline("ingest_payments")

	events := []pipeline.Event{
		rawEvent("0001", `{"id":"p1","amount":100}`),
		rawEvent("0002", `{"id":"p2","amount":200}`),
		rawEvent("0003", `{"id":"p3","amount":300}`),
	}
	r := &pipeline.Runner{
		Pipeline: p, Source: pipeline.NewMemoryStream(events...),
		Sink: txn, Checkpoints: checkpoints, DeadLetters: pipeline.NewMemoryDLQ(),
		BatchSize: 2,
	}
	res, err := r.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.Fetched != 3 || res.Upserted != 3 || res.Errors != 0 {
		t.Errorf("result: %+v", res)
	}
	if off, _ := checkpoints.Load("ingest_payments", "elo-payments"); off != "0003" {
		t.Errorf("checkpoint = %q, want 0003", off)
	}
	if sink.Count("Payment") != 3 {
		t.Errorf("payments = %d", sink.Count("Payment"))
	}

	// A second consumer over the same buffered stream resumes after the
	// checkpoint: only the two new events are processed.
	stream := pipeline.NewMemoryStream(append(events,
		rawEvent("0004", `{"id":"p4","amount":400}`),
		rawEvent("0005", `{"id":"p5","amount":500}`),
	)...)
	r2 := &pipeline.Runner{
		Pipeline: p, Source: stream,
		Sink: txn, Checkpoints: checkpoints, DeadLetters: pipeline.NewMemoryDLQ(),
	}
	res2, err := r2.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res2.Fetched != 2 || res2.Upserted != 2 {
		t.Errorf("resume result: %+v", res2)
	}
	if off, _ := checkpoints.Load("ingest_payments", "elo-payments"); off != "0005" {
		t.Errorf("checkpoint = %q, want 0005", off)
	}
	if sink.Count("Payment") != 5 {
		t.Errorf("payments = %d, want 5", sink.Count("Payment"))
	}
}

func TestStreamRunnerDeadLettersMalformedEventsAndContinues(t *testing.T) {
	checkpoints := pipeline.NewMemoryCheckpoints()
	sink := pipeline.NewMemorySink()
	dlq := pipeline.NewMemoryDLQ()
	p := streamPipeline("ingest_payments")
	r := &pipeline.Runner{
		Pipeline: p,
		Source: pipeline.NewMemoryStream(
			rawEvent("0001", `{"id":"p1"}`),
			rawEvent("0002", `{{{ definitely not json`),
			rawEvent("0003", `{"id":"p3"}`),
		),
		Sink: &pipeline.MemoryTxnSink{Sink: sink, Checkpoints: checkpoints}, Checkpoints: checkpoints,
		DeadLetters: dlq,
	}
	res, err := r.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.Fetched != 3 || res.Upserted != 2 || res.Errors != 1 {
		t.Errorf("result: %+v", res)
	}
	entries := dlq.Entries()
	if len(entries) != 1 {
		t.Fatalf("dead letters: %+v", entries)
	}
	e := entries[0]
	if e.Offset != "0002" || e.Pipeline != "ingest_payments" || e.Group != "elo-payments" || !strings.Contains(e.Error, "malformed") {
		t.Errorf("dead letter: %+v", e)
	}
	// The stream never blocked: checkpoint moved past the poison event.
	if off, _ := checkpoints.Load("ingest_payments", "elo-payments"); off != "0003" {
		t.Errorf("checkpoint = %q, want 0003", off)
	}
}

func TestStreamRunnerCommitFailureLeavesCheckpointUntouched(t *testing.T) {
	checkpoints := pipeline.NewMemoryCheckpoints()
	sink := pipeline.NewMemorySink()
	txn := &pipeline.MemoryTxnSink{Sink: sink, Checkpoints: checkpoints, FailFirst: 1}
	p := streamPipeline("ingest_payments")
	r := &pipeline.Runner{
		Pipeline: p, Source: pipeline.NewMemoryStream(rawEvent("0001", `{"id":"p1"}`)),
		Sink: txn, Checkpoints: checkpoints, DeadLetters: pipeline.NewMemoryDLQ(),
	}
	if _, err := r.Run(context.Background()); err == nil {
		t.Fatal("expected commit failure")
	}
	if off, _ := checkpoints.Load("ingest_payments", "elo-payments"); off != "" {
		t.Errorf("checkpoint advanced despite failed commit: %q", off)
	}
	// Exactly-once: re-running from the same buffered stream re-delivers.
	r2 := &pipeline.Runner{
		Pipeline: p, Source: pipeline.NewMemoryStream(rawEvent("0001", `{"id":"p1"}`)),
		Sink: txn, Checkpoints: checkpoints, DeadLetters: pipeline.NewMemoryDLQ(),
	}
	if _, err := r2.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if sink.Count("Payment") != 1 {
		t.Errorf("payments = %d, want 1", sink.Count("Payment"))
	}
}

func TestStreamRunnerHandlesBackpressureWithSmallBuffer(t *testing.T) {
	// More events than the bounded channel holds: the reader must block and
	// resume rather than drop events.
	checkpoints := pipeline.NewMemoryCheckpoints()
	sink := pipeline.NewMemorySink()
	stream := pipeline.NewMemoryStream()
	for i := 0; i < 100; i++ {
		stream.Append(rawEvent(fmt.Sprintf("%04d", i), fmt.Sprintf(`{"id":"p%d"}`, i)))
	}
	r := &pipeline.Runner{
		Pipeline: streamPipeline("ingest_payments"), Source: stream,
		Sink: &pipeline.MemoryTxnSink{Sink: sink, Checkpoints: checkpoints}, Checkpoints: checkpoints,
		DeadLetters: pipeline.NewMemoryDLQ(),
		Buffer:      4, BatchSize: 3,
	}
	res, err := r.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.Fetched != 100 || res.Upserted != 100 {
		t.Errorf("result: %+v", res)
	}
	if sink.Count("Payment") != 100 {
		t.Errorf("payments = %d", sink.Count("Payment"))
	}
}
