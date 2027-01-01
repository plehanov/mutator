// Package adapters предоставляет CLI и MCP поверх сценариев приложения.
package adapters

import (
	"context"
	"github.com/plehanov/mutator/internal/application"
	"github.com/plehanov/mutator/internal/domain"
	"github.com/plehanov/mutator/internal/infrastructure"
)

type Config = domain.Config
type Job = domain.Job
type State = domain.State
type Entry = domain.Entry
type Estimate = domain.Estimate
type HostSample = domain.HostSample
type Catalog = domain.Catalog
type Selection = domain.Selection
type BatchManifest = domain.BatchManifest
type Toolchain = domain.Toolchain
type idMatcher struct{}

func (idMatcher) MatchString(s string) bool { return domain.SafeID(s) }

var safeID idMatcher

func loadConfig(s string) (Config, error)  { return infrastructure.LoadConfig(s) }
func loadState(s string) (*State, error)   { return infrastructure.LoadState(s) }
func decodeFile(s string, v any) error     { return infrastructure.DecodeFile(s, v) }
func atomicBytes(s string, b []byte) error { return infrastructure.AtomicBytes(s, b) }
func publishJSON(s string, v any) error    { return infrastructure.PublishJSON(s, v) }
func validateJob(j Job) error              { return domain.ValidateJob(j) }
func resolveCatalog(c Catalog, s Selection, b string) ([]Job, error) {
	return domain.ResolveCatalog(c, s, b)
}
func submit(s, path string) error                   { return infrastructure.Submit(s, path) }
func submitBatch(s string, j []Job, b string) error { return infrastructure.SubmitBatch(s, j, b) }
func resolveTools(c Config, j Job, s string, cores []domain.Core) ([]string, []string, error) {
	return infrastructure.ResolveTools(c, j, s, cores)
}
func markdownReport(s *State) string            { return infrastructure.MarkdownReport(s) }
func estimateBatch(s *State, b string) Estimate { return domain.EstimateBatch(s, b) }
func run(ctx context.Context, c Config, seed *domain.Heuristics, emit func(*State) error) error {
	return application.Run(ctx, c, infrastructure.NewRunnerBackend(), seed, emit)
}
