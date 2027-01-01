//go:build linux

package infrastructure

import (
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/plehanov/mutator/internal/domain"
)

func parseCPUList(s string) ([]int, error) {
	set := map[int]bool{}
	for _, part := range strings.Split(strings.TrimSpace(s), ",") {
		v := strings.Split(part, "-")
		if len(v) < 1 || len(v) > 2 {
			return nil, errors.New("invalid CPU list")
		}
		a, err := strconv.Atoi(v[0])
		if err != nil || a < 0 || a > 1<<20 {
			return nil, errors.New("invalid CPU index")
		}
		b := a
		if len(v) == 2 {
			b, err = strconv.Atoi(v[1])
			if err != nil || b < a || b > 1<<20 {
				return nil, errors.New("invalid CPU range")
			}
		}
		for i := a; i <= b; i++ {
			set[i] = true
		}
	}
	out := make([]int, 0, len(set))
	for n := range set {
		out = append(out, n)
	}
	sort.Ints(out)
	return out, nil
}

func readText(path string) (string, error) {
	b, err := os.ReadFile(path)
	return strings.TrimSpace(string(b)), err
}

func discoverCores() ([]Core, error) {
	status, err := readText("/proc/self/status")
	if err != nil {
		return nil, err
	}
	var allowed []int
	for _, line := range strings.Split(status, "\n") {
		if strings.HasPrefix(line, "Cpus_allowed_list:") {
			allowed, err = parseCPUList(strings.TrimSpace(strings.TrimPrefix(line, "Cpus_allowed_list:")))
			if err != nil {
				return nil, err
			}
		}
	}
	onlineText, err := readText("/sys/devices/system/cpu/online")
	if err != nil {
		return nil, err
	}
	online, err := parseCPUList(onlineText)
	if err != nil {
		return nil, err
	}
	allow, on := map[int]bool{}, map[int]bool{}
	for _, n := range allowed {
		allow[n] = true
	}
	for _, n := range online {
		on[n] = true
	}
	seen := map[string]bool{}
	var out []Core
	for _, n := range allowed {
		if !on[n] {
			continue
		}
		base := fmt.Sprintf("/sys/devices/system/cpu/cpu%d/topology", n)
		text, err := readText(filepath.Join(base, "thread_siblings_list"))
		if err != nil {
			return nil, err
		}
		siblings, err := parseCPUList(text)
		if err != nil {
			return nil, err
		}
		var cpus []int
		complete := true
		for _, s := range siblings {
			if on[s] {
				cpus = append(cpus, s)
				complete = complete && allow[s]
			}
		}
		key := cpuString(cpus)
		if complete && len(cpus) > 0 && !seen[key] {
			seen[key] = true
			node := 0
			nodes, _ := filepath.Glob(fmt.Sprintf("/sys/devices/system/cpu/cpu%d/node*", n))
			if len(nodes) > 0 {
				node, err = strconv.Atoi(strings.TrimPrefix(filepath.Base(nodes[0]), "node"))
				if err != nil {
					return nil, err
				}
			}
			out = append(out, Core{Key: key, CPUs: cpus, NUMANode: node})
		}
	}
	if len(out) == 0 {
		return nil, errors.New("no complete physical cores in the current CPU affinity")
	}
	return out, nil
}

func cpuString(cpus []int) string {
	var s []string
	for _, n := range cpus {
		s = append(s, strconv.Itoa(n))
	}
	return strings.Join(s, ",")
}

func acquireLock(path string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("resource locked: %s: %w", path, err)
	}
	return f, nil
}

func lockRoot() (string, error) {
	account, err := user.LookupId(strconv.Itoa(os.Geteuid()))
	if err != nil {
		return "", fmt.Errorf("resolve resource lock account: %w", err)
	}
	if !filepath.IsAbs(account.HomeDir) {
		return "", errors.New("resource lock account has no absolute home directory")
	}
	return filepath.Join(account.HomeDir, ".cache", "mutator", "locks"), nil
}

func sampleHost(prev HostSample) (HostSample, error) {
	var s HostSample
	mem, err := readText("/proc/meminfo")
	if err != nil {
		return s, err
	}
	found := false
	for _, line := range strings.Split(mem, "\n") {
		var kb int64
		if strings.HasPrefix(line, "MemAvailable:") {
			if _, err := fmt.Sscanf(line, "MemAvailable: %d kB", &kb); err != nil {
				return s, err
			}
			s.AvailableMiB = kb / 1024
			found = true
		}
	}
	if !found {
		return s, errors.New("MemAvailable is unavailable")
	}
	stat, err := readText("/proc/stat")
	if err != nil {
		return s, err
	}
	fields := strings.Fields(strings.Split(stat, "\n")[0])
	if len(fields) < 9 || fields[0] != "cpu" {
		return s, errors.New("invalid /proc/stat")
	}
	for i := 1; i <= 8; i++ {
		v, err := strconv.ParseUint(fields[i], 10, 64)
		if err != nil {
			return s, err
		}
		s.TotalTicks += v
		if i == 4 || i == 5 {
			s.IdleTicks += v
		}
	}
	if prev.TotalTicks > 0 && s.TotalTicks > prev.TotalTicks && s.IdleTicks >= prev.IdleTicks {
		s.CPUBusy = 100 * (1 - float64(s.IdleTicks-prev.IdleTicks)/float64(s.TotalTicks-prev.TotalTicks))
	}
	s.CPUTicks, s.CoreBusy = map[int]domain.CPUTicks{}, map[int]float64{}
	for _, line := range strings.Split(stat, "\n")[1:] {
		f := strings.Fields(line)
		if len(f) < 9 || !strings.HasPrefix(f[0], "cpu") {
			continue
		}
		n, err := strconv.Atoi(strings.TrimPrefix(f[0], "cpu"))
		if err != nil {
			continue
		}
		var ticks domain.CPUTicks
		for i := 1; i <= 8; i++ {
			v, err := strconv.ParseUint(f[i], 10, 64)
			if err != nil {
				return s, err
			}
			ticks.Total += v
			if i == 4 || i == 5 {
				ticks.Idle += v
			}
		}
		s.CPUTicks[n] = ticks
		old, known := prev.CPUTicks[n]
		if known && ticks.Total > old.Total && ticks.Idle >= old.Idle {
			busy := 100 * (1 - float64(ticks.Idle-old.Idle)/float64(ticks.Total-old.Total))
			s.CoreBusy[n] = busy
		} else {
			// До второго наблюдения ядро не считается свободным.
			s.CoreBusy[n] = 100
		}
	}
	psi, err := readText("/proc/pressure/memory")
	if err != nil {
		return s, fmt.Errorf("memory PSI required: %w", err)
	}
	if _, err := fmt.Sscanf(psi, "some avg10=%f", &s.MemoryPSI); err != nil {
		return s, err
	}
	return s, nil
}

func cgWrite(dir, name, value string) error {
	if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0600); err != nil {
		return fmt.Errorf("cgroup %s/%s: %w", dir, name, err)
	}
	return nil
}

func cgNumber(dir, name string) (int64, error) {
	s, err := readText(filepath.Join(dir, name))
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(s, 10, 64)
}

func createPool(c Config, name string) (string, error) {
	parent, err := filepath.EvalSymlinks(c.CgroupParent)
	if err != nil || parent != c.CgroupParent {
		return "", errors.New("cgroup_parent must exist and must not contain symlinks")
	}
	enabled, err := readText(filepath.Join(parent, "cgroup.subtree_control"))
	if err != nil {
		return "", err
	}
	controllers := []string{"cpu", "memory", "pids"}
	if c.AffinityMode != "process" {
		controllers = append(controllers, "cpuset")
	}
	for _, controller := range controllers {
		if !strings.Contains(" "+enabled+" ", " "+controller+" ") {
			return "", fmt.Errorf("delegated parent must already enable %s in cgroup.subtree_control; no ancestor settings were changed", controller)
		}
	}
	dir := filepath.Join(parent, "mutator-"+name)
	if err = os.Mkdir(dir, 0700); err != nil {
		return "", err
	}
	ok := false
	defer func() {
		if !ok {
			os.Remove(dir)
		}
	}()
	settings := [][2]string{
		{"memory.max", strconv.FormatInt(c.MemoryMiB*MiB, 10)},
		{"memory.high", strconv.FormatInt(c.MemoryMiB*MiB*9/10, 10)},
		{"memory.swap.max", "0"},
		{"cgroup.subtree_control", "+cpu +memory +pids"},
	}
	if c.AffinityMode != "process" {
		settings[len(settings)-1][1] += " +cpuset"
	}
	for _, pair := range settings {
		if err := cgWrite(dir, pair[0], pair[1]); err != nil {
			return "", err
		}
	}
	ok = true
	return dir, nil
}

func createJobCgroup(pool string, j Job, cores []Core) (string, *os.File, error) {
	dir := filepath.Join(pool, j.ID)
	if err := os.Mkdir(dir, 0700); err != nil {
		return "", nil, err
	}
	ok := false
	defer func() {
		if !ok {
			os.Remove(dir)
		}
	}()
	var cpus []int
	for _, core := range cores {
		cpus = append(cpus, core.CPUs...)
	}
	settings := [][2]string{
		{"memory.max", strconv.FormatInt(j.MemoryMiB*MiB, 10)},
		{"memory.swap.max", "0"},
		{"memory.oom.group", "1"},
		{"pids.max", strconv.Itoa(j.Pids)},
	}
	nodes := map[int]bool{}
	var nodeIDs []int
	for _, core := range cores {
		if !nodes[core.NUMANode] {
			nodes[core.NUMANode] = true
			nodeIDs = append(nodeIDs, core.NUMANode)
		}
	}
	if cgroupHasCpuset(dir) {
		settings = append(settings, [2]string{"cpuset.cpus", cpuString(cpus)}, [2]string{"cpuset.mems", cpuString(nodeIDs)})
	}
	for _, pair := range settings {
		if err := cgWrite(dir, pair[0], pair[1]); err != nil {
			return "", nil, err
		}
	}
	f, err := os.Open(dir)
	if err != nil {
		return "", nil, err
	}
	ok = true
	return dir, f, nil
}

func populated(dir string) (bool, error) {
	s, err := readText(filepath.Join(dir, "cgroup.events"))
	if err != nil {
		return false, err
	}
	return strings.Contains(s, "populated 1"), nil
}

func killCgroup(dir string) error {
	p, err := populated(dir)
	if err != nil {
		return err
	}
	if p {
		if err := cgWrite(dir, "cgroup.kill", "1"); err != nil {
			return err
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		p, err = populated(dir)
		if err != nil || !p {
			return err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("processes remain in %s; resources are not safe to release", dir)
		}
		time.Sleep(25 * time.Millisecond)
	}
}
