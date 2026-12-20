package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	planID         = "release-bench"
	serialRuns     = 24
	concurrentRuns = 64
	workers        = 8
	totalTimeout   = 30 * time.Second

	workflow = `{"version":1,"id":"` + planID + `","start":"route","steps":[
  {"id":"route","type":"branch","field":"priority","equals":true,"onTrue":"matched","onFalse":"other"},
  {"id":"matched","type":"end"},
  {"id":"other","type":"end"}
]}`
)

type report struct {
	SchemaVersion   int               `json:"schema_version"`
	Executable      string            `json:"executable"`
	ExecutableBytes int64             `json:"executable_bytes"`
	ColdStartMS     float64           `json:"cold_start_ms"`
	IdleRSSBytes    int64             `json:"idle_rss_bytes"`
	Serial          latency           `json:"serial"`
	Concurrent      throughput        `json:"concurrent"`
	Restart         replay            `json:"restart"`
	Data            footprint         `json:"data"`
	Methodology     map[string]string `json:"methodology"`
}

type latency struct {
	Runs  int     `json:"runs"`
	P50MS float64 `json:"p50_ms"`
	P95MS float64 `json:"p95_ms"`
}

type throughput struct {
	Runs          int     `json:"runs"`
	Workers       int     `json:"workers"`
	ElapsedMS     float64 `json:"elapsed_ms"`
	RunsPerSecond float64 `json:"runs_per_second"`
}

type replay struct {
	ReadyMS        float64 `json:"ready_ms"`
	ExpectedRuns   int     `json:"expected_runs"`
	ReplayedRuns   int     `json:"replayed_runs"`
	ExpectedEvents int     `json:"expected_events"`
	ReplayedEvents int     `json:"replayed_events"`
}

type footprint struct {
	HomeBytes       int64 `json:"home_bytes"`
	RunJournalBytes int64 `json:"run_journal_bytes"`
	AuditBytes      int64 `json:"audit_bytes"`
}

func main() {
	if len(os.Args) != 2 || !filepath.IsAbs(os.Args[1]) {
		fmt.Fprintln(os.Stderr, "usage: go run ./release/bench <absolute-path-to-executable>")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, totalTimeout)
	defer cancel()
	result, err := benchmark(ctx, os.Args[1])
	if err == nil {
		encoder := json.NewEncoder(os.Stdout)
		encoder.SetIndent("", "  ")
		err = encoder.Encode(result)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "bench:", err)
		os.Exit(1)
	}
}

func benchmark(ctx context.Context, executable string) (out report, err error) {
	info, err := os.Stat(executable)
	if err != nil {
		return out, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return out, errors.New("executable must be an executable regular file")
	}
	home, err := os.MkdirTemp("/tmp", "tuktuk-bench-")
	if err != nil {
		return out, err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(home)) }()

	out.SchemaVersion, out.Executable, out.ExecutableBytes = 1, executable, info.Size()
	out.Methodology = map[string]string{
		"platform":   "Linux amd64; private /tmp home; air-gapped deployment profile",
		"startup":    "process launch through authenticated GET /api/v1/plans; 2 ms discovery polling; OS caches left intact",
		"idle_rss":   "/proc/<pid>/status VmRSS after empty readiness and before workload",
		"workload":   "one branch and one end per run, alternating synthetic boolean inputs; no model or external work",
		"serial":     "one HTTP POST /api/v1/runs at a time through full response decoding; nearest-rank percentiles",
		"throughput": "wall time for concurrent starts through full completed responses; after serial starts",
		"replay":     "graceful stop and restart of the same home; compare run IDs, terminal states, event counts and hashes",
		"storage":    "sum of regular file lengths in the stopped home after replay verification; not disk blocks",
	}

	started := make([]runView, serialRuns+concurrentRuns)
	err = withServer(ctx, executable, home, func(api client, pid int, ready time.Duration, plans []string) error {
		if len(plans) != 0 {
			return errors.New("empty home unexpectedly contains workflows")
		}
		out.ColdStartMS = millis(ready)
		var err error
		out.IdleRSSBytes, err = idleRSS(pid)
		if err != nil {
			return err
		}
		if err = os.WriteFile(filepath.Join(home, "workflows", planID+".json"), []byte(workflow), 0600); err != nil {
			return err
		}
		var times [serialRuns]time.Duration
		for i := range times {
			started[i], times[i], err = api.start(ctx, i)
			if err != nil {
				return err
			}
		}
		slices.Sort(times[:])
		out.Serial = latency{serialRuns, millis(nearestRank(times[:], 50)), millis(nearestRank(times[:], 95))}
		out.Concurrent, err = concurrent(ctx, api, started[serialRuns:])
		return err
	})
	if err != nil {
		return out, fmt.Errorf("empty start and workload: %w", err)
	}

	err = withServer(ctx, executable, home, func(api client, _ int, ready time.Duration, plans []string) error {
		if !slices.Equal(plans, []string{planID}) {
			return errors.New("workflow missing after restart")
		}
		var err error
		out.Restart, err = verifyReplay(ctx, api, started)
		out.Restart.ReadyMS = millis(ready)
		return err
	})
	if err != nil {
		return out, fmt.Errorf("populated restart: %w", err)
	}
	out.Data, err = dataBytes(ctx, home)
	return out, err
}

func millis(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

func nearestRank(sorted []time.Duration, percentile int) time.Duration {
	return sorted[(percentile*len(sorted)+99)/100-1]
}

type summary struct {
	ID     string `json:"id"`
	PlanID string `json:"planId"`
	Status string `json:"status"`
}

type event struct {
	Seq  int    `json:"seq"`
	Prev string `json:"prevHash"`
	Hash string `json:"hash"`
}

type runView struct {
	summary
	Task struct {
		StepID string `json:"stepId"`
	} `json:"task"`
	LastSeq int     `json:"lastSeq"`
	Events  []event `json:"events"`
}

var runID = regexp.MustCompile(`^[0-9a-f]{32}$`)

func (api client) start(ctx context.Context, index int) (run runView, duration time.Duration, err error) {
	priority := index%2 == 0
	body := fmt.Appendf(nil, `{"planId":"%s","input":{"priority":%t},"commandId":"bench-%03d"}`, planID, priority, index)
	began := time.Now()
	err = api.request(ctx, http.MethodPost, "/runs", body, &run)
	duration = time.Since(began)
	if err == nil {
		step := "other"
		if priority {
			step = "matched"
		}
		if !runID.MatchString(run.ID) || run.PlanID != planID || run.Status != "completed" || run.Task.StepID != step {
			err = errors.New("workflow did not complete at the expected step")
		} else {
			err = run.checkHistory()
		}
	}
	if err != nil {
		err = fmt.Errorf("start %d: %w", index, err)
	}
	return run, duration, err
}

func (run runView) checkHistory() error {
	if run.LastSeq < 3 || len(run.Events) != run.LastSeq {
		return fmt.Errorf("run %s: expected complete history (last sequence %d, got %d events)", run.ID, run.LastSeq, len(run.Events))
	}
	previous := "0000000000000000000000000000000000000000000000000000000000000000"
	for i, event := range run.Events {
		if event.Seq != i+1 || event.Prev != previous || len(event.Hash) != 64 {
			return fmt.Errorf("run %s: invalid history chain at event %d", run.ID, i+1)
		}
		previous = event.Hash
	}
	return nil
}

func concurrent(ctx context.Context, api client, runs []runView) (throughput, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	var once sync.Once
	var firstErr error
	began := time.Now()
	for worker := range workers {
		wg.Go(func() {
			for i := worker; i < len(runs) && ctx.Err() == nil; i += workers {
				run, _, err := api.start(ctx, serialRuns+i)
				if err != nil {
					once.Do(func() { firstErr = err; cancel() })
					return
				}
				runs[i] = run
			}
		})
	}
	wg.Wait()
	elapsed := time.Since(began)
	if firstErr != nil {
		return throughput{}, firstErr
	}
	if err := ctx.Err(); err != nil {
		return throughput{}, err
	}
	return throughput{len(runs), workers, millis(elapsed), float64(len(runs)) / elapsed.Seconds()}, nil
}

func verifyReplay(ctx context.Context, api client, started []runView) (counts replay, err error) {
	counts.ExpectedRuns = len(started)
	byID := make(map[string]runView, len(started))
	for _, run := range started {
		if _, exists := byID[run.ID]; exists {
			return counts, fmt.Errorf("duplicate run ID %s returned by start", run.ID)
		}
		byID[run.ID] = run
		counts.ExpectedEvents += len(run.Events)
	}
	var listed []summary
	if err := api.request(ctx, http.MethodGet, "/runs", nil, &listed); err != nil {
		return counts, err
	}
	if len(listed) != counts.ExpectedRuns {
		return counts, fmt.Errorf("replay listed %d runs, want %d", len(listed), counts.ExpectedRuns)
	}
	for _, run := range listed {
		before, ok := byID[run.ID]
		if !ok || before.summary != run {
			return counts, fmt.Errorf("unexpected replayed run: %+v", run)
		}
		delete(byID, run.ID)
		var after runView
		if err := api.request(ctx, http.MethodGet, "/runs/"+run.ID, nil, &after); err != nil {
			return counts, err
		}
		if err := compareHistory(before, after); err != nil {
			return counts, err
		}
		counts.ReplayedRuns++
		counts.ReplayedEvents += len(after.Events)
	}
	return counts, nil
}

func compareHistory(before, after runView) error {
	if after.summary != before.summary || after.Task != before.Task || after.LastSeq != before.LastSeq || !slices.Equal(after.Events, before.Events) {
		return fmt.Errorf("run %s: state or history changed after restart", before.ID)
	}
	return nil
}

func dataBytes(ctx context.Context, home string) (out footprint, err error) {
	err = filepath.WalkDir(home, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		out.HomeBytes += info.Size()
		switch {
		case path == filepath.Join(home, "audit.jsonl"):
			out.AuditBytes = info.Size()
		case strings.HasPrefix(path, filepath.Join(home, "runs")+string(filepath.Separator)) && d.Name() == "events.jsonl":
			out.RunJournalBytes += info.Size()
		}
		return nil
	})
	return out, err
}
