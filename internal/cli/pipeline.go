package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/fab-oss/foundry/internal/jsonout"
	"github.com/fab-oss/foundry/internal/logx"
	"github.com/fab-oss/foundry/internal/ontology"
	"github.com/fab-oss/foundry/internal/pipeline"
	"github.com/spf13/cobra"
)

// newPipelineCmd implements the FDE workflow from elo_pipelines.md §11:
// `fab pipeline run/status/show/replay`. The command is self-contained: it
// reads pipelines/*.yaml (plus layers/*/pipelines/) relative to --root or the
// cwd, runs on-demand passes against the source-adapter registry, and records
// every run in .fab/pipeline-runs.json so status/show work across invocations.
//
// Sources that need live infra (kafka/sqs/grpc/s3, or unbound database/
// ontology/ai) surface the structured adapter-not-installed error from
// elo_adapters.md instead of a stack trace.
func newPipelineCmd() *cobra.Command {
	var root string
	cmd := &cobra.Command{Use: "pipeline", Short: "Run and inspect data-ingest pipelines."}
	cmd.PersistentFlags().StringVar(&root, "root", "", "foundry root holding pipelines/ (default: current directory)")
	cmd.AddCommand(
		newPipelineRunCmd(&root),
		newPipelineStatusCmd(&root),
		newPipelineShowCmd(&root),
		newPipelineReplayCmd(&root),
	)
	return cmd
}

func newPipelineRunCmd(root *string) *cobra.Command {
	return &cobra.Command{
		Use:   "run <name>",
		Short: "Run a pipeline on demand (elo_pipelines.md §3).",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, err := pipelineRoot(*root)
			if err != nil {
				return err
			}
			p, err := findPipeline(dir, args[0])
			if err != nil {
				return pipelineFail(cmd, "PIPELINE_NOT_FOUND", err,
					&jsonout.Fix{Command: "fab pipeline status", Description: "list the pipelines declared under pipelines/"})
			}
			src, err := pipeline.NewSourceRegistry().New(sourceAdapter(p), pipeline.SourceConfig{
				Pipeline: p,
				Source:   p.Spec.Source,
				BaseDir:  dir,
			})
			if err != nil {
				return pipelineFail(cmd, "ADAPTER_NOT_INSTALLED", err,
					&jsonout.Fix{Command: "fab adapter list", Description: "bind a provider for this source adapter in foundry.yaml, or use the file/webhook source for local development"})
			}
			res, err := pipeline.Engine{Source: src, Sink: pipeline.NewMemorySink()}.Run(cmd.Context(), p)
			if err != nil {
				return pipelineFail(cmd, "PIPELINE_RUN_FAILED", err, nil)
			}
			rec := pipeline.RunRecord{RunID: pipeline.NewRunID(), Trigger: "on_demand", Result: res}
			if err := runStore(dir).Record(rec); err != nil {
				return err
			}
			if globalJSON {
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(rec))
			}
			logx.Info("pipeline: %s", res.Pipeline)
			logx.Info("  run_id: %s  trigger: on_demand", rec.RunID)
			logx.Info("  records: fetched=%d upserted=%d skipped=%d conflicts=%d deleted=%d errors=%d",
				res.Fetched, res.Upserted, res.Skipped, res.Conflicts, res.Deleted, res.Errors)
			logx.Info("  duration: %dms", res.DurationMS)
			return nil
		},
	}
}

func newPipelineStatusCmd(root *string) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show every pipeline with its last run (elo_pipelines.md §11).",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, err := pipelineRoot(*root)
			if err != nil {
				return err
			}
			pipelines, err := loadPipelines(dir)
			if err != nil {
				return pipelineFail(cmd, "PIPELINES_UNREADABLE", err, nil)
			}
			type entry struct {
				Pipeline  string              `json:"pipeline"`
				Streaming bool                `json:"streaming"`
				LastRun   *pipeline.RunRecord `json:"last_run,omitempty"`
			}
			store := runStore(dir)
			entries := make([]entry, 0, len(pipelines))
			for i := range pipelines {
				p := &pipelines[i]
				e := entry{Pipeline: p.Metadata.Name, Streaming: p.Spec.Trigger.Streaming != nil}
				if runs, err := store.ForPipeline(p.Metadata.Name); err == nil && len(runs) > 0 {
					last := runs[len(runs)-1]
					e.LastRun = &last
				}
				entries = append(entries, e)
			}
			if globalJSON {
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(entries))
			}
			if len(entries) == 0 {
				logx.Info("no pipelines declared under %s", filepath.Join(dir, "pipelines"))
				return nil
			}
			for _, e := range entries {
				kind := "batch"
				if e.Streaming {
					kind = "streaming"
				}
				if e.LastRun == nil {
					logx.Info("%-28s %-10s never run", e.Pipeline, kind)
					continue
				}
				r := e.LastRun.Result
				logx.Info("%-28s %-10s last: %s  records: %d  errors: %d",
					e.Pipeline, kind, humanAgo(r.StartedAt), r.Upserted, r.Errors)
			}
			return nil
		},
	}
}

func newPipelineShowCmd(root *string) *cobra.Command {
	var runID string
	cmd := &cobra.Command{
		Use:   "show <name>",
		Short: "Inspect a pipeline run (latest, or --run-id).",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, err := pipelineRoot(*root)
			if err != nil {
				return err
			}
			store := runStore(dir)
			var rec pipeline.RunRecord
			if runID != "" {
				got, ok, err := store.Get(runID)
				if err != nil {
					return pipelineFail(cmd, "RUN_AMBIGUOUS", err, nil)
				}
				if !ok || got.Result.Pipeline != args[0] {
					return pipelineFail(cmd, "RUN_NOT_FOUND",
						fmt.Errorf("pipeline %s has no run %s", args[0], runID),
						&jsonout.Fix{Command: "fab pipeline show " + args[0], Description: "omit --run-id to see the latest run"})
				}
				rec = got
			} else {
				runs, err := store.ForPipeline(args[0])
				if err != nil {
					return err
				}
				if len(runs) == 0 {
					return pipelineFail(cmd, "RUN_NOT_FOUND",
						fmt.Errorf("pipeline %s has not been run yet", args[0]),
						&jsonout.Fix{Command: "fab pipeline run " + args[0], Description: "run the pipeline once to record a run"})
				}
				rec = runs[len(runs)-1]
			}
			if globalJSON {
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(rec))
			}
			r := rec.Result
			logx.Info("pipeline: %s", r.Pipeline)
			logx.Info("  run_id: %s", rec.RunID)
			logx.Info("  trigger: %s", rec.Trigger)
			logx.Info("  started_at: %s", r.StartedAt.Format(time.RFC3339))
			logx.Info("  duration_ms: %d", r.DurationMS)
			logx.Info("  records:")
			logx.Info("    fetched:   %d", r.Fetched)
			logx.Info("    upserted:  %d", r.Upserted)
			logx.Info("    skipped:   %d", r.Skipped)
			logx.Info("    conflicts: %d", r.Conflicts)
			logx.Info("    deleted:   %d", r.Deleted)
			logx.Info("    errors:    %d", r.Errors)
			return nil
		},
	}
	cmd.Flags().StringVar(&runID, "run-id", "", "show a specific run (full id or unique prefix)")
	return cmd
}

func newPipelineReplayCmd(root *string) *cobra.Command {
	var from string
	cmd := &cobra.Command{
		Use:   "replay <name> --from <timestamp>",
		Short: "Reset a streaming pipeline's checkpoint and re-run buffered events.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, err := pipelineRoot(*root)
			if err != nil {
				return err
			}
			p, err := findPipeline(dir, args[0])
			if err != nil {
				return pipelineFail(cmd, "PIPELINE_NOT_FOUND", err,
					&jsonout.Fix{Command: "fab pipeline status", Description: "list the pipelines declared under pipelines/"})
			}
			if p.Spec.Trigger.Streaming == nil {
				return pipelineFail(cmd, "NOT_STREAMING",
					fmt.Errorf("pipeline %s is not a streaming pipeline", p.Metadata.Name),
					&jsonout.Fix{Command: "fab pipeline run " + p.Metadata.Name, Description: "batch pipelines re-run with `fab pipeline run`"})
			}
			ts, err := time.Parse(time.RFC3339, from)
			if err != nil {
				return pipelineFail(cmd, "BAD_TIMESTAMP",
					fmt.Errorf("--from %q is not RFC3339 (e.g. 2026-03-14T00:00:00Z): %w", from, err), nil)
			}
			events, err := loadBufferedEvents(dir, p.Metadata.Name, ts)
			if err != nil {
				return pipelineFail(cmd, "NO_BUFFERED_EVENTS", err,
					&jsonout.Fix{Description: fmt.Sprintf("streaming sources buffer events at %s as JSON lines {\"offset\": ..., \"data\": {...}}", streamBufferPath(dir, p.Metadata.Name))})
			}
			group := p.Spec.Trigger.Streaming.ConsumerGroup
			if group == "" {
				group = "default"
			}
			checkpoints := &pipeline.FileCheckpoints{Path: filepath.Join(dir, ".fab", "checkpoints.json")}
			// Reset the checkpoint to the replay start; the pre-filtered
			// buffered stream then re-delivers everything at or after --from.
			if err := checkpoints.Save(p.Metadata.Name, group, ""); err != nil {
				return err
			}
			sink := pipeline.NewMemorySink()
			r := &pipeline.Runner{
				Pipeline:    p,
				Source:      pipeline.NewMemoryStream(events...),
				Sink:        &pipeline.MemoryTxnSink{Sink: sink, Checkpoints: checkpoints},
				Checkpoints: checkpoints,
				DeadLetters: pipeline.NewMemoryDLQ(),
			}
			res, err := r.Run(context.Background())
			if err != nil {
				return pipelineFail(cmd, "REPLAY_FAILED", err, nil)
			}
			rec := pipeline.RunRecord{RunID: pipeline.NewRunID(), Trigger: "replay", Result: res}
			if err := runStore(dir).Record(rec); err != nil {
				return err
			}
			if globalJSON {
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(rec))
			}
			logx.Info("replayed %s from %s: %d events, %d upserted, %d errors",
				res.Pipeline, from, res.Fetched, res.Upserted, res.Errors)
			return nil
		},
	}
	cmd.Flags().StringVar(&from, "from", "", "RFC3339 timestamp to replay from (required)")
	_ = cmd.MarkFlagRequired("from")
	return cmd
}

// pipelineRoot resolves the foundry root: --root flag, else cwd.
func pipelineRoot(flag string) (string, error) {
	if flag != "" {
		return flag, nil
	}
	return os.Getwd()
}

// loadPipelines reads pipelines/*.yaml at the foundry root plus each layer's
// pipelines/ directory (elo_pipelines.md §10).
func loadPipelines(root string) ([]ontology.Pipeline, error) {
	dirs := []string{filepath.Join(root, "pipelines")}
	if layers, err := os.ReadDir(filepath.Join(root, "layers")); err == nil {
		for _, e := range layers {
			if e.IsDir() {
				dirs = append(dirs, filepath.Join(root, "layers", e.Name(), "pipelines"))
			}
		}
	}
	var out []ontology.Pipeline
	for _, dir := range dirs {
		if _, err := os.Stat(dir); err != nil {
			continue
		}
		l, err := ontology.LoadDir(dir)
		if err != nil {
			return nil, err
		}
		out = append(out, l.Pipelines...)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Metadata.Name < out[j].Metadata.Name })
	return out, nil
}

func findPipeline(root, name string) (*ontology.Pipeline, error) {
	pipelines, err := loadPipelines(root)
	if err != nil {
		return nil, err
	}
	for i := range pipelines {
		if pipelines[i].Metadata.Name == name {
			return &pipelines[i], nil
		}
	}
	return nil, fmt.Errorf("pipeline %q not found under %s", name, filepath.Join(root, "pipelines"))
}

func sourceAdapter(p *ontology.Pipeline) string {
	if p.Spec.Source.Adapter == "" {
		return "slice"
	}
	return p.Spec.Source.Adapter
}

func runStore(root string) pipeline.RunStore {
	return &pipeline.FileRunStore{Path: filepath.Join(root, ".fab", "pipeline-runs.json")}
}

func streamBufferPath(root, name string) string {
	return filepath.Join(root, ".fab", "streams", name+".jsonl")
}

// loadBufferedEvents reads the local stream buffer (JSON lines) and keeps
// events with offset >= the replay timestamp. Each line is either
// {"offset": "...", "data": {...}} or a bare object (offset defaults to "").
func loadBufferedEvents(root, name string, from time.Time) ([]pipeline.Event, error) {
	path := streamBufferPath(root, name)
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("no buffered events for pipeline %s (%s)", name, path)
	}
	defer f.Close()
	cutoff := from.UTC().Format(time.RFC3339)
	var events []pipeline.Event
	scanner := bufio.NewScanner(f)
	for line := 1; scanner.Scan(); line++ {
		raw := scanner.Bytes()
		if len(raw) == 0 {
			continue
		}
		var envelope struct {
			Offset string         `json:"offset"`
			Data   map[string]any `json:"data"`
		}
		ev := pipeline.Event{Raw: append([]byte(nil), raw...)}
		if err := json.Unmarshal(raw, &envelope); err == nil && envelope.Data != nil {
			ev.Offset = envelope.Offset
			ev.Data = envelope.Data
			if ev.Offset < cutoff {
				continue
			}
		}
		// Lines without a parseable {offset, data} envelope are kept: bare
		// objects still decode in the runner; malformed ones dead-letter.
		events = append(events, ev)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	if len(events) == 0 {
		return nil, fmt.Errorf("no buffered events for pipeline %s at or after %s (%s)", name, cutoff, path)
	}
	return events, nil
}

// pipelineFail emits a structured error in --json mode and the plain error
// otherwise (elo_agentic.md §3: errors carry a fix an agent can act on).
func pipelineFail(cmd *cobra.Command, code string, err error, fix *jsonout.Fix) error {
	if globalJSON {
		return jsonout.Write(cmd.OutOrStdout(), jsonout.Fail(code, err.Error(), fix))
	}
	return err
}

func humanAgo(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds ago", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	}
}
