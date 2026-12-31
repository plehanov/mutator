//go:build linux

package infrastructure

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"unsafe"
)

func cgroupHasCpuset(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, "cpuset.cpus.effective"))
	return err == nil
}

// LaunchPinned выполняет привязку текущего потока до exec рабочей команды.
// После exec остаётся только этот поток; потомки наследуют его маску CPU.
func LaunchPinned(args []string) error {
	if len(args) == 0 || !filepath.IsAbs(args[0]) {
		return errors.New("invalid pinned command")
	}
	cpus, err := parseCPUList(os.Getenv("MUTATOR_CPUS"))
	if err != nil || len(cpus) == 0 {
		return errors.New("invalid MUTATOR_CPUS")
	}
	size := cpus[len(cpus)-1]/8 + 1
	if size < 128 {
		size = 128
	}
	mask := make([]byte, size)
	for _, cpu := range cpus {
		mask[cpu/8] |= 1 << uint(cpu%8)
	}
	runtime.LockOSThread()
	_, _, errno := syscall.RawSyscall(syscall.SYS_SCHED_SETAFFINITY, 0, uintptr(size), uintptr(unsafe.Pointer(&mask[0])))
	if errno != 0 {
		return errno
	}
	return syscall.Exec(args[0], args, os.Environ())
}
