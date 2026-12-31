package infrastructure

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func currentCgroup() (string, error) {
	s, err := readText("/proc/self/cgroup")
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(s, "\n") {
		if strings.HasPrefix(line, "0::/") {
			return filepath.Join("/sys/fs/cgroup", strings.TrimPrefix(line, "0::/")), nil
		}
	}
	return "", errors.New("unified cgroups v2 required")
}

// PrepareDelegation изменяет только отдельную cgroup текущего процесса.
// Наличие чужого процесса запрещает подготовку, даже если права её допускают.
func PrepareDelegation(parent, mode string) error {
	own, err := currentCgroup()
	if err != nil {
		return err
	}
	if own != parent || parent == "/sys/fs/cgroup" {
		return errors.New("--delegate-self requires cgroup_parent=self in a dedicated delegated systemd service")
	}
	pids, err := readText(filepath.Join(parent, "cgroup.procs"))
	if err != nil {
		return err
	}
	fields := strings.Fields(pids)
	if len(fields) != 1 || fields[0] != strconv.Itoa(os.Getpid()) {
		return errors.New("refusing delegation: current cgroup contains other processes")
	}
	controllers, err := readText(filepath.Join(parent, "cgroup.controllers"))
	if err != nil {
		return err
	}
	names := []string{"cpu", "memory", "pids"}
	enable := "+cpu +memory +pids"
	if mode != "process" {
		names = append(names, "cpuset")
		enable += " +cpuset"
	}
	for _, name := range names {
		if !strings.Contains(" "+controllers+" ", " "+name+" ") {
			return fmt.Errorf("controller %s is not delegated", name)
		}
	}
	manager := filepath.Join(parent, "manager")
	if err := os.Mkdir(manager, 0700); err != nil {
		return err
	}
	if err := cgWrite(manager, "cgroup.procs", strconv.Itoa(os.Getpid())); err != nil {
		return err
	}
	return cgWrite(parent, "cgroup.subtree_control", enable)
}

func ancestorHeadroom(pool string) (int64, error) {
	available := int64(1 << 60)
	for parent := filepath.Dir(pool); parent != "/sys/fs/cgroup"; parent = filepath.Dir(parent) {
		if !strings.HasPrefix(parent, "/sys/fs/cgroup/") {
			return 0, errors.New("invalid cgroup hierarchy")
		}
		max, err := readText(filepath.Join(parent, "memory.max"))
		if err != nil {
			return 0, err
		}
		if max == "max" {
			continue
		}
		limit, err := strconv.ParseInt(max, 10, 64)
		if err != nil {
			return 0, err
		}
		current, err := cgNumber(parent, "memory.current")
		if err != nil {
			return 0, err
		}
		headroom := (limit - current) / MiB
		if headroom < available {
			available = headroom
		}
	}
	return available, nil
}
