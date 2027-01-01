//go:build linux

package adapters

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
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

type poolAttempt struct {
	Machine string `json:"machine"`
	Batch   string `json:"batch"`
	State   string `json:"state"`
	Reason  string `json:"reason,omitempty"`
	Log     string `json:"log,omitempty"`
}

type poolJournal struct {
	Version int                      `json:"version"`
	Run     string                   `json:"run"`
	Input   string                   `json:"input"`
	Tasks   map[string][]poolAttempt `json:"tasks"`
}

type poolDispatch struct {
	config   poolAccessConfig
	input    domain.PoolPlanningInput
	plan     domain.PoolPlanningResult
	journal  poolJournal
	path     string
	machines map[string]poolAccess
	tasks    map[string]domain.PoolTask
	send     func(context.Context, poolAccess, string, any, any) error
}

func poolDispatchCLI(args []string, out io.Writer) error {
	f := flag.NewFlagSet("pool dispatch", flag.ContinueOnError)
	f.SetOutput(out)
	configPath := f.String("config", "", "stand access configuration")
	inputPath := f.String("input", "", "verified inventory and explicit workload")
	journalPath := f.String("journal", "", "persistent dispatch journal")
	wait := f.Duration("wait", 0, "wait duration before returning current status")
	recoverAttempt := f.Bool("recover", false, "resume the same batch on its original machine")
	move := f.String("move", "", "fence a never-submitted attempt, then assign TASK=MACHINE")
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if f.NArg() != 0 || *configPath == "" || *inputPath == "" || *journalPath == "" || *wait < 0 || *wait > 7*24*time.Hour {
		return errors.New("pool dispatch requires --config, --input and --journal, with wait up to 7 days")
	}
	path, err := filepath.Abs(*journalPath)
	if err != nil {
		return err
	}
	lease, err := (infrastructure.Backend{}).AcquireLock(path + ".lock")
	if err != nil {
		return err
	}
	defer lease.Close()
	d := poolDispatch{path: path, machines: map[string]poolAccess{}, tasks: map[string]domain.PoolTask{}, send: callStand}
	if err := decodeFile(*configPath, &d.config); err != nil {
		return err
	}
	if _, err := validatePoolAccess(d.config); err != nil {
		return err
	}
	if err := decodeFile(*inputPath, &d.input); err != nil {
		return err
	}
	d.plan, err = domain.PlanPool(d.input)
	if err != nil {
		return err
	}
	if !d.plan.Ready {
		return errors.New("pool plan has unassigned tasks; inspect pool plan before dispatch")
	}
	for _, machine := range d.config.Machines {
		if !machine.Disabled {
			d.machines[machine.ID] = machine
		}
	}
	for _, task := range d.input.Tasks {
		if len(task.ID) > 65 {
			return fmt.Errorf("pool task ID is too long for dispatch: %s", task.ID)
		}
		d.tasks[task.ID] = task
	}
	for _, assignment := range d.plan.Assignments {
		if _, ok := d.machines[assignment.Machine]; !ok {
			return fmt.Errorf("machine %s is absent from enabled access configuration", assignment.Machine)
		}
	}
	if err := d.loadJournal(); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *wait > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, *wait)
		defer cancel()
	}
	if *move != "" {
		task, machine, ok := strings.Cut(*move, "=")
		if !ok {
			return errors.New("--move requires TASK=MACHINE")
		}
		if err := d.move(ctx, task, machine); err != nil {
			return err
		}
	}
	for {
		if err := d.step(ctx, *recoverAttempt); err != nil {
			return err
		}
		finished, success := d.summary()
		if *wait == 0 || finished || ctx.Err() != nil {
			err := json.NewEncoder(out).Encode(struct {
				Run      string                   `json:"run"`
				Journal  string                   `json:"journal"`
				Finished bool                     `json:"finished"`
				Success  bool                     `json:"success"`
				Tasks    map[string][]poolAttempt `json:"tasks"`
			}{d.journal.Run, path, finished, success, d.journal.Tasks})
			if err != nil {
				return err
			}
			if finished && !success {
				return &CommandError{Code: 1, Message: "pool dispatch completed with unsuccessful tasks"}
			}
			return nil
		}
		timer := time.NewTimer(2 * time.Second)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
		}
	}
}

func (d *poolDispatch) loadJournal() error {
	data, err := json.Marshal(struct {
		Access poolAccessConfig
		Input  domain.PoolPlanningInput
	}{d.config, d.input})
	if err != nil {
		return err
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(data))
	err = decodeFile(d.path, &d.journal)
	if os.IsNotExist(err) {
		var id [16]byte
		if _, err := rand.Read(id[:]); err != nil {
			return err
		}
		d.journal = poolJournal{Version: 1, Run: hex.EncodeToString(id[:]), Input: digest, Tasks: map[string][]poolAttempt{}}
		return d.save()
	}
	if err != nil {
		return err
	}
	if d.journal.Version != 1 || d.journal.Input != digest || len(d.journal.Run) != 32 ||
		!domain.SafeID(d.journal.Run) || d.journal.Tasks == nil {
		return errors.New("dispatch journal is invalid or belongs to different inputs")
	}
	for id, attempts := range d.journal.Tasks {
		if _, ok := d.tasks[id]; !ok || len(attempts) == 0 {
			return fmt.Errorf("invalid task in dispatch journal: %s", id)
		}
		for i, attempt := range attempts {
			if _, ok := d.machines[attempt.Machine]; !ok || attempt.Batch != d.attemptID(id, i) {
				return fmt.Errorf("invalid attempt in dispatch journal: %s", id)
			}
			if i+1 < len(attempts) && attempt.State != "fenced" {
				return errors.New("an earlier attempt was not fenced")
			}
		}
	}
	return nil
}

func (d *poolDispatch) save() error {
	data, err := json.MarshalIndent(d.journal, "", "  ")
	if err != nil {
		return err
	}
	return atomicBytes(d.path, append(data, '\n'))
}

func (d *poolDispatch) attemptID(task string, sequence int) string {
	key := sha256.Sum256([]byte(fmt.Sprintf("%s:%s:%d", d.journal.Run, task, sequence)))
	return fmt.Sprintf("pool-%x", key[:12])
}

func (d *poolDispatch) addAttempt(task, machine string) {
	attempts := d.journal.Tasks[task]
	d.journal.Tasks[task] = append(attempts, poolAttempt{Machine: machine, Batch: d.attemptID(task, len(attempts)), State: "reserved"})
}

func (d *poolDispatch) step(ctx context.Context, recoverAttempt bool) error {
	for _, assignment := range d.plan.Assignments {
		if ctx.Err() != nil {
			return nil
		}
		task := d.tasks[assignment.Task]
		attempts := d.journal.Tasks[task.ID]
		if len(attempts) == 0 {
			ready, failed := d.dependencies(task)
			if failed {
				d.addAttempt(task.ID, assignment.Machine)
				attempts = d.journal.Tasks[task.ID]
				attempts[0].State, attempts[0].Reason = "blocked", "dependency failed"
				if err := d.save(); err != nil {
					return err
				}
				continue
			}
			if !ready {
				continue
			}
			d.addAttempt(task.ID, assignment.Machine)
			attempts = d.journal.Tasks[task.ID]
		}
		attempt := &attempts[len(attempts)-1]
		if poolAttemptTerminal(attempt.State) || attempt.State == "fenced" {
			continue
		}
		action := "status"
		if attempt.State == "reserved" {
			action = "start"
			attempt.State = "sending"
			// Persist machine and batch before crossing the transport boundary.
			if err := d.save(); err != nil {
				return err
			}
		}
		status, err := d.contact(ctx, task, *attempt, action)
		if err == nil && action == "status" && recoverAttempt &&
			(status.State == "not_submitted" || status.State == "submitted") {
			status, err = d.contact(ctx, task, *attempt, "start")
		}
		previous := *attempt
		if err != nil {
			attempt.State, attempt.Reason = "unconfirmed", err.Error()
		} else {
			if status.State == attempt.State && status.Reason == "" {
				status.Reason = attempt.Reason
			}
			attempt.State, attempt.Reason, attempt.Log = status.State, status.Reason, status.Log
		}
		if previous != *attempt {
			if err := d.save(); err != nil {
				return err
			}
		}
	}
	return nil
}

func (d *poolDispatch) move(ctx context.Context, id, destination string) error {
	task, found := d.tasks[id]
	attempts := d.journal.Tasks[id]
	if !found || len(attempts) == 0 {
		return errors.New("move requires an existing attempt")
	}
	last := &attempts[len(attempts)-1]
	if last.Machine == destination || poolAttemptTerminal(last.State) {
		return errors.New("move requires a different stand and an uncompleted attempt")
	}
	var compatible bool
	if _, ok := d.machines[destination]; ok {
		for _, node := range d.input.Machines {
			if node.ID == destination && domain.PoolTaskCompatible(d.input, node, task) &&
				node.Cores >= task.Cores && node.MemoryMiB >= task.MemoryMiB && node.MaxParallel > 0 {
				compatible = true
			}
		}
	}
	if !compatible {
		return errors.New("destination is not a compatible stand with enough resources")
	}
	status, err := d.contact(ctx, task, *last, "fence")
	if err != nil {
		return fmt.Errorf("could not confirm a fence on %s; no attempt moved: %w", last.Machine, err)
	}
	if status.State != "fenced" {
		return fmt.Errorf("attempt on %s may have been submitted (%s); no attempt moved", last.Machine, status.State)
	}
	last.State, last.Reason = "fenced", "confirmed never submitted by original stand"
	d.addAttempt(id, destination)
	return d.save()
}

func (d *poolDispatch) contact(ctx context.Context, task domain.PoolTask, attempt poolAttempt, action string) (poolWorkerStatus, error) {
	var status poolWorkerStatus
	machine := d.machines[attempt.Machine]
	toolchainKey := d.input.ToolchainKey
	if len(task.Platforms) != 0 || len(task.Inputs) != 0 {
		toolchainKey = ""
		for _, node := range d.input.Machines {
			if node.ID == machine.ID && domain.PoolTaskCompatible(d.input, node, task) {
				toolchainKey = node.ToolchainKey
				break
			}
		}
		if toolchainKey == "" {
			return status, errors.New("attempt has no compatible stand observation")
		}
	}
	snapshotKey := d.input.SnapshotKey
	if len(task.Inputs) != 0 {
		snapshotKey = d.input.TaskSnapshots[task.ID]
	}
	req := poolWorkerRequest{Version: 1, Action: action, Batch: attempt.Batch, Task: task, Probe: standProbeRequest(d.config, machine, []domain.PoolTask{task}),
		SnapshotKey: strings.ToLower(snapshotKey), ToolchainKey: strings.ToLower(toolchainKey)}
	err := d.send(ctx, machine, "__task", req, &status)
	if err == nil && !poolAttemptTerminal(status.State) {
		switch status.State {
		case "not_submitted", "submitted", "queued", "running", "fenced":
		default:
			err = fmt.Errorf("unknown stand task state: %q", status.State)
		}
	}
	return status, err
}

func (d *poolDispatch) dependencies(task domain.PoolTask) (ready, failed bool) {
	ready = true
	for _, id := range task.DependsOn {
		attempts := d.journal.Tasks[id]
		if len(attempts) == 0 {
			ready = false
			continue
		}
		state := attempts[len(attempts)-1].State
		if state == "succeeded" {
			continue
		}
		if poolAttemptTerminal(state) {
			return false, true
		}
		ready = false
	}
	return ready, false
}

func (d *poolDispatch) summary() (finished, success bool) {
	finished, success = true, true
	for id := range d.tasks {
		attempts := d.journal.Tasks[id]
		if len(attempts) == 0 {
			return false, false
		}
		state := attempts[len(attempts)-1].State
		finished = finished && poolAttemptTerminal(state)
		success = success && state == "succeeded"
	}
	return finished, success
}

func poolAttemptTerminal(state string) bool {
	switch state {
	case "succeeded", "failed", "oom", "timed_out", "cancelled", "interrupted", "blocked", "rejected":
		return true
	default:
		return false
	}
}
