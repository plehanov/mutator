// Package domain содержит модель очереди без зависимостей от ОС и хранилища.
package domain

import "time"

const MiB int64 = 1024 * 1024

type Config struct {
	Version                  int                          `json:"version"`
	StateDir                 string                       `json:"state_dir"`
	CgroupParent             string                       `json:"cgroup_parent"`
	AffinityMode             string                       `json:"affinity_mode"`
	MemoryMiB                int64                        `json:"memory_mib"`
	SystemReserveMiB         int64                        `json:"system_reserve_mib"`
	ReserveCores             int                          `json:"reserve_cores"`
	MaxParallel              int                          `json:"max_parallel"`
	InitialParallel          int                          `json:"initial_parallel"`
	TuneWindowSec            int                          `json:"tune_window_sec"`
	MaxCoreBusy              float64                      `json:"max_core_busy_percent"`
	MaxCPUBusy               float64                      `json:"max_cpu_busy_percent"`
	MaxMemoryPSI             float64                      `json:"max_memory_psi_avg10"`
	PollMS                   int                          `json:"poll_ms"`
	LogLimitMiB              int64                        `json:"log_limit_mib"`
	ExitWhenIdle             bool                         `json:"exit_when_idle"`
	Tools                    Toolchain                    `json:"tools"`
	Toolchains               map[string]Toolchain         `json:"toolchains,omitempty"`
	MutationDefaultResources *MutationResources           `json:"mutation_default_resources,omitempty"`
	MutationProfileResources map[string]MutationResources `json:"mutation_profile_resources,omitempty"`
	MutationBuildCacheScope  string                       `json:"mutation_build_cache_scope,omitempty"`
}

type Toolchain struct {
	Executables map[string]string `json:"executables,omitempty"`
	PathDirs    []string          `json:"path_dirs,omitempty"`
	Env         map[string]string `json:"env,omitempty"`
}

type Job struct {
	Version       int                 `json:"version"`
	ID            string              `json:"id"`
	Batch         string              `json:"batch,omitempty"`
	TestID        string              `json:"test_id,omitempty"`
	Labels        map[string][]string `json:"labels,omitempty"`
	Toolchain     string              `json:"toolchain,omitempty"`
	Tools         *Toolchain          `json:"tools,omitempty"`
	Profile       string              `json:"profile"`
	Command       []string            `json:"command"`
	Dir           string              `json:"dir"`
	Env           map[string]string   `json:"env,omitempty"`
	Cores         int                 `json:"cores"`
	Threads       int                 `json:"threads,omitempty"`
	WorkspaceMode string              `json:"workspace_mode,omitempty"`
	MemoryMiB     int64               `json:"memory_mib"`
	Pids          int                 `json:"pids"`
	TimeoutSec    int                 `json:"timeout_sec"`
	Priority      int                 `json:"priority"`
	DependsOn     []string            `json:"depends_on,omitempty"`
	Locks         []string            `json:"locks,omitempty"`
	ResultFile    string              `json:"result_file,omitempty"`
}

type Core struct {
	Key      string `json:"key"`
	CPUs     []int  `json:"cpus"`
	NUMANode int    `json:"numa_node"`
}

type CPUTicks struct{ Total, Idle uint64 }

type HostSample struct {
	AvailableMiB int64            `json:"available_mib"`
	CPUBusy      float64          `json:"cpu_busy_percent"`
	MemoryPSI    float64          `json:"memory_psi_avg10"`
	TotalTicks   uint64           `json:"-"`
	IdleTicks    uint64           `json:"-"`
	CoreBusy     map[int]float64  `json:"logical_cpu_busy_percent,omitempty"`
	CPUTicks     map[int]CPUTicks `json:"-"`
}

type Entry struct {
	Job          Job              `json:"job"`
	Status       string           `json:"status"`
	Reason       string           `json:"reason,omitempty"`
	Submitted    time.Time        `json:"submitted"`
	Started      time.Time        `json:"started,omitempty"`
	Finished     time.Time        `json:"finished,omitempty"`
	Attempt      int              `json:"attempt"`
	ExitCode     int              `json:"exit_code"`
	Cores        []Core           `json:"cores,omitempty"`
	PeakMiB      int64            `json:"peak_mib"`
	CPUUsec      *int64           `json:"cpu_usec,omitempty"`
	LogTruncated bool             `json:"log_truncated"`
	Counts       map[string]int64 `json:"counts,omitempty"`
	RuntimeKey   string           `json:"runtime_key,omitempty"`
}

type State struct {
	Version        int               `json:"version"`
	Sequence       uint64            `json:"sequence"`
	PhysicalCores  int               `json:"physical_cores"`
	ParallelTarget int               `json:"parallel_target"`
	TuningReason   string            `json:"tuning_reason,omitempty"`
	Phase          string            `json:"phase"`
	HardwareKey    string            `json:"hardware_key"`
	Seed           *Heuristics       `json:"seed,omitempty"`
	RunID          string            `json:"run_id"`
	Config         Config            `json:"config"`
	Updated        time.Time         `json:"updated"`
	Paused         bool              `json:"paused"`
	Host           HostSample        `json:"host"`
	Waiting        string            `json:"waiting,omitempty"`
	Entries        map[string]*Entry `json:"entries"`
}

type Estimate struct {
	LowSec  int64  `json:"low_sec"`
	HighSec int64  `json:"high_sec"`
	Note    string `json:"note"`
}

type Outcome struct {
	ID           string
	Status       string
	Reason       string
	ExitCode     int
	PeakMiB      int64
	CPUUsec      *int64
	Truncated    bool
	Counts       map[string]int64
	CleanupError error
}
