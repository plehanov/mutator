//go:build linux

package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/plehanov/mutator/internal/domain"
	"github.com/plehanov/mutator/internal/infrastructure"
)

var version = "0.2.0-beta.4"

func CLI(args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: mutator init|validate|run|submit|status|watch|report|pause|resume|cancel|scenario|mutation|pool|version [--workspace DIR]")
	}
	action := args[0]
	if action == "mutation" {
		return mutationCLI(args[1:], out)
	}
	if action == "pool" {
		return poolCLI(args[1:], out)
	}
	if action == "__mutation-worker" {
		return mutationWorkerCLI(args[1:], out)
	}
	if action == "__external-mutation-worker" {
		return externalMutationWorkerCLI(args[1:], out)
	}
	if action == "__external-mutation-monitor" {
		return externalMonitorCLI(args[1:], out)
	}
	if action == "__exec" {
		return infrastructure.LaunchPinned(args[1:])
	}
	if action == "mcp" {
		return serveMCP(os.Stdin, out)
	}
	if action == "version" {
		_, err := fmt.Fprintln(out, version)
		return err
	}
	f := flag.NewFlagSet(action, flag.ContinueOnError)
	f.SetOutput(out)
	workspace := f.String("workspace", ".", "directory containing configs/ and out/")
	group := f.String("group", "", "comma-separated group names")
	test := f.String("test", "", "comma-separated test IDs")
	match := f.String("match", "", "comma-separated label=value pairs (AND keys, OR values)")
	exclude := f.String("exclude", "", "comma-separated excluded test IDs")
	all := f.Bool("all", false, "explicitly select the entire catalog")
	batch := f.String("batch", "", "batch ID to submit or track")
	jobPath := f.String("job", "", "standalone job JSON instead of catalog selection")
	catalogPath := f.String("catalog", "", "client-owned catalog JSON; default configs/catalog.json")
	toolsPath := f.String("tools", "", "client-owned toolchain JSON, overrides host tools")
	heuristicsPath := f.String("heuristics", "", "client-owned heuristics JSON used as a bounded initial hint")
	delegate := f.Bool("delegate-self", false, "prepare only this process's dedicated delegated systemd cgroup")
	quiet := f.Bool("quiet", false, "suppress run snapshots (status/watch remain available)")
	scenarioPath := f.String("scenario", "", "client-owned complete scenario JSON")
	detach := f.Bool("detach", false, "run scenario monitor in background and save final summary")
	tailBytes := f.Int64("tail-bytes", 8192, "bytes to read from the end of a task log (1..65536)")
	selectionPath := f.String("selection", "", "client-owned selection JSON")
	asJSON := f.Bool("json", false, "machine-readable snapshots (JSONL in run/watch)")
	follow := f.Bool("follow", false, "follow the submitted batch")
	id := f.String("id", "", "job ID for cancel")
	interval := f.Duration("interval", time.Second, "watch interval")
	if err := f.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if f.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	ws, err := filepath.Abs(*workspace)
	if err != nil {
		return err
	}
	if action == "init" {
		return initWorkspace(ws, out)
	}
	c, err := loadConfig(filepath.Join(ws, "configs", "host.json"))
	if err != nil {
		return err
	}
	if *delegate && action != "run" {
		return errors.New("--delegate-self is only valid for run")
	}
	if *toolsPath != "" {
		if err := decodeFile(*toolsPath, &c.Tools); err != nil {
			return err
		}
	}
	selected := *all || *group != "" || *test != "" || *match != "" || *selectionPath != ""
	enqueue := func() (string, error) {
		if *jobPath != "" {
			if selected || *batch != "" {
				return "", errors.New("--job cannot be combined with selection or --batch")
			}
			var j Job
			if err := decodeFile(*jobPath, &j); err != nil {
				return "", err
			}
			if err := validateJob(j); err != nil {
				return "", err
			}
			if _, _, err := resolveTools(c, j, "", nil); err != nil {
				return "", err
			}
			t := domain.EffectiveTools(c, j)
			j.Tools = &t
			if j.Batch == "" {
				j.Batch = j.ID
			}
			return j.Batch, publishJSON(filepath.Join(c.StateDir, "jobs", j.ID+".json"), j)
		}
		if !selected {
			return "", errors.New("specify --group, --test, --match, --selection, --all or --job")
		}
		path := *catalogPath
		if path == "" {
			path = filepath.Join(ws, "configs", "catalog.json")
		}
		var catalog Catalog
		if err := decodeFile(path, &catalog); err != nil {
			return "", err
		}
		for i := range catalog.Tests {
			if !filepath.IsAbs(catalog.Tests[i].Dir) {
				catalog.Tests[i].Dir = filepath.Join(filepath.Dir(path), catalog.Tests[i].Dir)
				catalog.Tests[i].Dir, err = filepath.Abs(catalog.Tests[i].Dir)
				if err != nil {
					return "", err
				}
			}
		}
		var sel Selection
		if *selectionPath != "" {
			if err := decodeFile(*selectionPath, &sel); err != nil {
				return "", err
			}
		}
		sel.Groups = append(sel.Groups, splitNames(*group)...)
		sel.Tests = append(sel.Tests, splitNames(*test)...)
		sel.Exclude = append(sel.Exclude, splitNames(*exclude)...)
		if *all {
			for _, j := range catalog.Tests {
				sel.Tests = append(sel.Tests, j.ID)
			}
		}
		if sel.Match == nil {
			sel.Match = map[string][]string{}
		}
		for _, pair := range splitNames(*match) {
			key, value, ok := strings.Cut(pair, "=")
			if !ok || key == "" || value == "" {
				return "", errors.New("--match expects key=value")
			}
			sel.Match[key] = append(sel.Match[key], value)
		}
		b := *batch
		if b == "" {
			b = fmt.Sprintf("batch-%d", time.Now().UnixNano())
		}
		jobs, err := resolveCatalog(catalog, sel, b)
		if err != nil {
			return "", err
		}
		for i, j := range jobs {
			if _, _, err := resolveTools(c, j, "", nil); err != nil {
				return "", fmt.Errorf("%s: %w", j.ID, err)
			}
			t := domain.EffectiveTools(c, j)
			jobs[i].Tools = &t
		}
		if action == "validate" {
			return b, json.NewEncoder(out).Encode(BatchManifest{Version: 1, ID: b, Jobs: jobs})
		}
		return b, submitBatch(c.StateDir, jobs, b)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	switch action {
	case "scenario":
		if *scenarioPath == "" {
			return errors.New("scenario requires --scenario FILE")
		}
		return scenario(ctx, ws, *scenarioPath, *detach, *asJSON, out)
	case "validate":
		if *jobPath != "" {
			var j Job
			if err := decodeFile(*jobPath, &j); err != nil {
				return err
			}
			if err := validateJob(j); err != nil {
				return err
			}
			_, _, err := resolveTools(c, j, "", nil)
			return err
		}
		_, err := enqueue()
		return err
	case "submit":
		b, err := enqueue()
		if err != nil {
			return err
		}
		if err := json.NewEncoder(out).Encode(map[string]any{"accepted": true, "batch": b, "state_dir": c.StateDir}); err != nil {
			return err
		}
		if *follow {
			return watch(ctx, c.StateDir, b, *asJSON, *interval, out)
		}
		return nil
	case "run":
		if *delegate {
			if err := infrastructure.PrepareDelegation(c.CgroupParent, c.AffinityMode); err != nil {
				return err
			}
		}
		if selected || *jobPath != "" {
			if _, err := enqueue(); err != nil {
				return err
			}
		}
		var seed *domain.Heuristics
		if *heuristicsPath != "" {
			seed = &domain.Heuristics{}
			if err := decodeFile(*heuristicsPath, seed); err != nil {
				return err
			}
		}
		return run(ctx, c, seed, func(s *State) error {
			if *quiet {
				return nil
			}
			return printView(out, makeView(s, *batch), *asJSON)
		})
	case "logs":
		if !safeID.MatchString(*id) || *tailBytes < 1 || *tailBytes > 65536 {
			return errors.New("logs requires --id and tail-bytes 1..65536")
		}
		s, err := loadState(c.StateDir)
		if err != nil {
			return err
		}
		e := s.Entries[*id]
		if e == nil || e.Attempt == 0 {
			return errors.New("task has no log")
		}
		path := filepath.Join(c.StateDir, "artifacts", *id, fmt.Sprintf("attempt-%d", e.Attempt), "output.log")
		log, err := os.Open(path)
		if err != nil {
			return err
		}
		defer log.Close()
		info, err := log.Stat()
		if err != nil {
			return err
		}
		offset := info.Size() - *tailBytes
		if offset < 0 {
			offset = 0
		}
		if _, err := log.Seek(offset, io.SeekStart); err != nil {
			return err
		}
		_, err = io.Copy(out, io.LimitReader(log, *tailBytes))
		return err
	case "status", "report", "heuristics":
		s, err := loadState(c.StateDir)
		if err != nil {
			return err
		}
		if action == "heuristics" {
			return json.NewEncoder(out).Encode(domain.ExportHeuristics(s))
		}
		if action == "report" && !*asJSON {
			_, err := fmt.Fprint(out, markdownReport(filterState(s, *batch)))
			return err
		}
		return printView(out, makeView(s, *batch), *asJSON)
	case "watch":
		return watch(ctx, c.StateDir, *batch, *asJSON, *interval, out)
	case "pause":
		return atomicBytes(filepath.Join(c.StateDir, "control", "pause"), []byte("pause\n"))
	case "resume":
		err := os.Remove(filepath.Join(c.StateDir, "control", "pause"))
		if os.IsNotExist(err) {
			return nil
		}
		return err
	case "cancel":
		if !safeID.MatchString(*id) {
			return errors.New("cancel requires --id JOB_ID")
		}
		return atomicBytes(filepath.Join(c.StateDir, "control", "cancel", *id), []byte("cancel\n"))
	default:
		return errors.New("unknown command: " + action)
	}
}

func splitNames(s string) []string {
	var out []string
	for _, v := range strings.Split(s, ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

type View struct {
	Version        int              `json:"version"`
	RunID          string           `json:"run_id"`
	Sequence       uint64           `json:"sequence"`
	Updated        time.Time        `json:"updated"`
	Batch          string           `json:"batch,omitempty"`
	Statuses       map[string]int   `json:"statuses"`
	Counts         map[string]int64 `json:"counts"`
	ETA            Estimate         `json:"eta"`
	Host           HostSample       `json:"host"`
	Waiting        string           `json:"waiting,omitempty"`
	ParallelTarget int              `json:"parallel_target"`
	TuningReason   string           `json:"tuning_reason"`
	Phase          string           `json:"phase"`
	Tasks          []*Entry         `json:"tasks"`
}

func filterState(s *State, batch string) *State {
	copy := *s
	copy.Entries = map[string]*Entry{}
	for id, e := range s.Entries {
		if batch == "" || e.Job.Batch == batch {
			copy.Entries[id] = e
		}
	}
	return &copy
}

func makeView(s *State, batch string) View {
	sub := filterState(s, batch)
	v := View{Version: 1, RunID: s.RunID, Sequence: s.Sequence, Updated: s.Updated,
		Batch: batch, Host: s.Host, Waiting: s.Waiting, Statuses: map[string]int{},
		Counts: map[string]int64{}, ETA: estimateBatch(s, batch), Tasks: sub.Ordered()}
	v.ParallelTarget, v.TuningReason, v.Phase = s.ParallelTarget, s.TuningReason, s.Phase
	if s.Phase == "running" && time.Since(s.Updated) > time.Duration(s.Config.PollMS)*3*time.Millisecond+5*time.Second {
		v.Phase = "unresponsive"
		v.ETA = Estimate{Note: "unknown: runner snapshot is stale"}
	}
	for _, e := range sub.Entries {
		v.Statuses[e.Status]++
		for k, n := range e.Counts {
			v.Counts[k] += n
		}
	}
	return v
}

func printView(out io.Writer, v View, asJSON bool) error {
	if asJSON {
		return json.NewEncoder(out).Encode(v)
	}
	eta := v.ETA.Note
	if v.ETA.HighSec > 0 {
		eta = fmt.Sprintf("%s–%s (%s)", time.Duration(v.ETA.LowSec)*time.Second, time.Duration(v.ETA.HighSec)*time.Second, v.ETA.Note)
	}
	_, err := fmt.Fprintf(out, "%s seq=%d batch=%s states=%v counts=%v RAM_available=%dMiB CPU=%.1f%% ETA=%s wait=%q\n",
		v.Updated.Format(time.RFC3339), v.Sequence, v.Batch, v.Statuses, v.Counts,
		v.Host.AvailableMiB, v.Host.CPUBusy, eta, v.Waiting)
	return err
}

func watch(ctx context.Context, dir, batch string, asJSON bool, interval time.Duration, out io.Writer) error {
	if interval < 100*time.Millisecond || interval > time.Minute {
		return errors.New("--interval must be between 100ms and 1m")
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	var sequence uint64
	for {
		s, err := loadState(dir)
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		if err == nil && s.Sequence != sequence {
			sequence = s.Sequence
			v := makeView(s, batch)
			if err := printView(out, v, asJSON); err != nil {
				return err
			}
			if batch != "" && len(v.Tasks) > 0 && v.Statuses["queued"]+v.Statuses["running"] == 0 {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

func initWorkspace(dir string, out io.Writer) error {
	host := Config{Version: 1, StateDir: "../out",
		CgroupParent: "self",
		AffinityMode: "cpuset",
		MemoryMiB:    4096, SystemReserveMiB: 2048, ReserveCores: 1, MaxParallel: 8,
		InitialParallel: 1, TuneWindowSec: 30, MaxCoreBusy: 40,
		MaxCPUBusy: 95, MaxMemoryPSI: 5, PollMS: 1000, LogLimitMiB: 16, ExitWhenIdle: true}
	if err := publishJSON(filepath.Join(dir, "configs", "host.json"), host); err != nil {
		return err
	}
	catalog := Catalog{Version: 1, Tests: []Job{{
		Version: 1, ID: "example", Profile: "example", Command: []string{"/usr/bin/true"},
		Dir: dir, Cores: 1, MemoryMiB: 64, Pids: 32, TimeoutSec: 30,
		Labels: map[string][]string{"screen": {"example"}, "feature": {"smoke"}},
	}}, Groups: map[string]Selection{"smoke": {Match: map[string][]string{"feature": {"smoke"}}}}}
	if err := publishJSON(filepath.Join(dir, "configs", "catalog.json"), catalog); err != nil {
		return err
	}
	_, err := fmt.Fprintln(out, "Created configs/host.json and configs/catalog.json. Configure delegated cgroup_parent before run.")
	return err
}
