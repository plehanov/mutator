// Package infrastructure реализует файловое хранилище и Linux-исполнение.
package infrastructure

import (
	"context"
	"os"

	"github.com/plehanov/mutator/internal/domain"
	"github.com/plehanov/mutator/internal/ports"
)

type Config = domain.Config
type Toolchain = domain.Toolchain
type Job = domain.Job
type Core = domain.Core
type HostSample = domain.HostSample
type State = domain.State
type Entry = domain.Entry
type Outcome = domain.Outcome
type BatchManifest = domain.BatchManifest

const MiB = domain.MiB

type identifierMatcher struct{}

func (identifierMatcher) MatchString(s string) bool { return domain.SafeID(s) }

var safeID identifierMatcher

func validateJob(j Job) error { return domain.ValidateJob(j) }

type Backend struct {
	queue *queueInventory
}

func NewRunnerBackend() Backend {
	return Backend{queue: &queueInventory{}}
}

var _ ports.Backend = Backend{}

func (Backend) LoadState(s string) (*State, error) { return loadState(s) }
func (Backend) SaveState(s *State) error           { return saveState(s) }
func (b Backend) Ingest(s *State) error {
	if b.queue == nil {
		return ingest(s)
	}
	return b.queue.ingest(s)
}
func (Backend) WriteReports(s *State) error                   { return writeReports(s) }
func (Backend) AtomicJSON(s string, v any) error              { return atomicJSON(s, v) }
func (Backend) DecodeFile(s string, v any) error              { return decodeFile(s, v) }
func (Backend) LockRoot() (string, error)                     { return lockRoot() }
func (Backend) AcquireLock(s string) (*os.File, error)        { return acquireLock(s) }
func (Backend) DiscoverCores() ([]Core, error)                { return discoverCores() }
func (Backend) SampleHost(s HostSample) (HostSample, error)   { return sampleHost(s) }
func (Backend) CreatePool(c Config, s string) (string, error) { return createPool(c, s) }
func (Backend) CreateJobCgroup(s string, j Job, c []Core) (string, *os.File, error) {
	return createJobCgroup(s, j, c)
}
func (Backend) RecoverPool(s string) error               { return recoverPool(s) }
func (Backend) RemoveCgroup(s string) error              { return os.Remove(s) }
func (Backend) ReadText(s string) (string, error)        { return readText(s) }
func (Backend) ParseCPUList(s string) ([]int, error)     { return parseCPUList(s) }
func (Backend) CgroupNumber(s, n string) (int64, error)  { return cgNumber(s, n) }
func (Backend) AncestorHeadroom(s string) (int64, error) { return ancestorHeadroom(s) }
func (Backend) Execute(ctx context.Context, c Config, e Entry, s string, f *os.File, result string, done chan<- Outcome) {
	executeJob(ctx, c, e, s, f, result, done)
}

func LoadConfig(s string) (Config, error)           { return loadConfig(s) }
func LoadState(s string) (*State, error)            { return loadState(s) }
func DecodeFile(s string, v any) error              { return decodeFile(s, v) }
func AtomicBytes(s string, b []byte) error          { return atomicBytes(s, b) }
func PublishJSON(s string, v any) error             { return publishJSON(s, v) }
func Submit(s, path string) error                   { return submit(s, path) }
func SubmitBatch(s string, j []Job, b string) error { return submitBatch(s, j, b) }
func ResolveTools(c Config, j Job, s string, cores []Core) ([]string, []string, error) {
	return resolveTools(c, j, s, cores)
}
func MarkdownReport(s *State) string { return markdownReport(s) }
