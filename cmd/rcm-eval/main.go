// Command rcm-eval runs the scripted RCM comparison. It calls no model.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"sort"

	"github.com/Imkumar80/agent-orchestrator-/internal/rcm/eval"
)

type aggregate struct {
	Condition             string   `json:"condition"`
	Runs                  int      `json:"runs"`
	SuccessRate           float64  `json:"task_success_rate"`
	ExecutionFailures     int      `json:"execution_failures"`
	MeanToolCalls         float64  `json:"mean_tool_calls"`
	MeanRepeatedObs       float64  `json:"mean_repeated_observations"`
	MeanEstInputTokens    float64  `json:"mean_est_input_tokens"`
	MeanEstOutputTokens   float64  `json:"mean_est_output_tokens"`
	MeanEstTotalTokens    float64  `json:"mean_est_total_tokens"`
	MeanPeakContextBytes  float64  `json:"mean_peak_context_bytes"`
	MeanFinalContextBytes float64  `json:"mean_final_context_bytes"`
	MeanBookmarkBytes     float64  `json:"mean_bookmark_storage_bytes"`
	MeanRetrievals        float64  `json:"mean_bookmark_retrievals"`
	RecoveryAccuracy      *float64 `json:"recovery_accuracy"` // null when no recovery was attempted
}

type output struct {
	Config eval.Config            `json:"config"`
	Label  string                 `json:"label"`
	Kinds  map[string]string      `json:"measurement_kinds"`
	NotRun []string               `json:"not_run_needs_approval"`
	ByTask map[string][]aggregate `json:"aggregates_by_task"`
	Runs   []eval.Run             `json:"runs"`
}

func main() {
	configPath := flag.String("config", "docs/rcm/eval/config.json", "experiment configuration")
	outPath := flag.String("out", "docs/rcm/results/mock_results.json", "result file")
	flag.Parse()
	raw, err := os.ReadFile(*configPath)
	if err != nil {
		fail(err)
	}
	var cfg eval.Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		fail(err)
	}
	runs, err := eval.Execute(context.Background(), cfg)
	if err != nil {
		fail(err)
	}
	out := output{Config: cfg, Runs: runs, ByTask: map[string][]aggregate{},
		Label: "MOCK/SCRIPTED RUN. No model or provider was called. Corpus, agent policy and tasks are synthetic; results show mechanism behaviour, not real-agent performance.",
		Kinds: map[string]string{
			"tool_calls, repeated_observations, bookmark_*, retrievals, recovery_*, task_success, execution_failures, *_context_bytes": "counted",
			"est_input_tokens, est_output_tokens, est_total_tokens":                                                                    "estimated (bytes/4; each scripted model call is assumed to re-read the whole context; no prompt caching modelled)",
			"provider_reported_tokens": "not available (no provider was run)",
		},
		NotRun: []string{
			"Provider-reported input/output/total tokens with a real model (needs approval: spends money)",
			"Real Codex CLI end-to-end task success (needs approval; also RCM cannot shrink Codex's own context, see docs/rcm/02_feasibility_report.md)",
			"Conventional LLM summarization arm (needs approval; the 'truncate' arm is a lossy deterministic stand-in, not an LLM summary)",
			"Wall-clock latency",
		}}
	byTask := map[string]map[string][]eval.Run{}
	for _, r := range runs {
		if byTask[r.Task] == nil {
			byTask[r.Task] = map[string][]eval.Run{}
		}
		byTask[r.Task][r.Condition] = append(byTask[r.Task][r.Condition], r)
	}
	for task, conds := range byTask {
		for _, c := range cfg.Conditions {
			out.ByTask[task] = append(out.ByTask[task], summarize(c.Name, conds[c.Name]))
		}
	}
	if err := os.MkdirAll(dir(*outPath), 0o755); err != nil {
		fail(err)
	}
	data, _ := json.MarshalIndent(out, "", "  ")
	if err := os.WriteFile(*outPath, append(data, '\n'), 0o644); err != nil {
		fail(err)
	}
	tasks := make([]string, 0, len(out.ByTask))
	for t := range out.ByTask {
		tasks = append(tasks, t)
	}
	sort.Strings(tasks)
	fmt.Println(out.Label)
	for _, t := range tasks {
		fmt.Printf("\ntask %s\n%-14s %5s %7s %9s %8s %10s %9s %8s\n", t, "condition", "succ", "tools", "repeated", "estTot", "peakCtxB", "bmBytes", "recov")
		for _, a := range out.ByTask[t] {
			rec := "n/a"
			if a.RecoveryAccuracy != nil {
				rec = fmt.Sprintf("%.2f", *a.RecoveryAccuracy)
			}
			fmt.Printf("%-14s %5.2f %7.1f %9.1f %8.0f %10.0f %9.0f %8s\n", a.Condition, a.SuccessRate, a.MeanToolCalls, a.MeanRepeatedObs, a.MeanEstTotalTokens, a.MeanPeakContextBytes, a.MeanBookmarkBytes, rec)
		}
	}
	fmt.Println("\nwrote", *outPath)
}

func summarize(name string, runs []eval.Run) aggregate {
	a := aggregate{Condition: name, Runs: len(runs)}
	var checks, exact int
	n := float64(len(runs))
	for _, r := range runs {
		if r.Success {
			a.SuccessRate++
		}
		a.ExecutionFailures += r.ExecutionFailures
		a.MeanToolCalls += float64(r.ToolCalls)
		a.MeanRepeatedObs += float64(r.RepeatedObservations)
		a.MeanEstInputTokens += float64(r.EstInputTokens)
		a.MeanEstOutputTokens += float64(r.EstOutputTokens)
		a.MeanEstTotalTokens += float64(r.EstTotalTokens)
		a.MeanPeakContextBytes += float64(r.PeakContextBytes)
		a.MeanFinalContextBytes += float64(r.FinalContextBytes)
		a.MeanBookmarkBytes += float64(r.BookmarkStorageBytes)
		a.MeanRetrievals += float64(r.BookmarkRetrievals)
		checks += r.RecoveryChecks
		exact += r.RecoveryExact
	}
	for _, p := range []*float64{&a.SuccessRate, &a.MeanToolCalls, &a.MeanRepeatedObs, &a.MeanEstInputTokens, &a.MeanEstOutputTokens, &a.MeanEstTotalTokens, &a.MeanPeakContextBytes, &a.MeanFinalContextBytes, &a.MeanBookmarkBytes, &a.MeanRetrievals} {
		*p /= n
	}
	if checks > 0 {
		v := float64(exact) / float64(checks)
		a.RecoveryAccuracy = &v
	}
	return a
}

func dir(p string) string {
	for i := len(p) - 1; i >= 0; i-- {
		if p[i] == '/' {
			return p[:i]
		}
	}
	return "."
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "rcm-eval:", err)
	os.Exit(1)
}
