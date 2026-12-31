// Package ports задаёт границы сценариев приложения с внешней средой.
package ports

import (
	"context"
	"os"

	"github.com/plehanov/mutator/internal/domain"
)

type Repository interface {
	LoadState(string) (*domain.State, error)
	SaveState(*domain.State) error
	Ingest(*domain.State) error
	WriteReports(*domain.State) error
	AtomicJSON(string, any) error
	DecodeFile(string, any) error
}

type Runtime interface {
	LockRoot() (string, error)
	AcquireLock(string) (*os.File, error)
	DiscoverCores() ([]domain.Core, error)
	SampleHost(domain.HostSample) (domain.HostSample, error)
	CreatePool(domain.Config, string) (string, error)
	CreateJobCgroup(string, domain.Job, []domain.Core) (string, *os.File, error)
	RecoverPool(string) error
	RemoveCgroup(string) error
	ReadText(string) (string, error)
	ParseCPUList(string) ([]int, error)
	CgroupNumber(string, string) (int64, error)
	AncestorHeadroom(string) (int64, error)
	Execute(context.Context, domain.Config, domain.Entry, string, *os.File, string, chan<- domain.Outcome)
}

type Backend interface {
	Repository
	Runtime
}
