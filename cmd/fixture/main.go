// Программа fixture нужна только для изолированных проверок оркестратора.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

func main() {
	duration := flag.Duration("duration", 200*time.Millisecond, "длительность")
	allocate := flag.Int("alloc-mib", 0, "память")
	exit := flag.Int("exit", 0, "код завершения")
	spawn := flag.Bool("spawn", false, "оставить потомка")
	logBytes := flag.Int("log-bytes", 0, "размер вывода")
	flag.Parse()
	if *spawn {
		cmd := exec.Command(os.Args[0], "-duration", "30s")
		if err := cmd.Start(); err != nil {
			panic(err)
		}
		fmt.Println("descendant", cmd.Process.Pid)
		_ = cmd.Process.Release()
		os.Exit(0)
	}
	var data []byte
	if *allocate > 0 {
		data = make([]byte, *allocate*1024*1024)
		for i := 0; i < len(data); i += 4096 {
			data[i] = 1
		}
	}
	for left := *logBytes; left > 0; {
		n := left
		if n > 4096 {
			n = 4096
		}
		fmt.Print(strings.Repeat("x", n))
		left -= n
	}
	time.Sleep(*duration)
	runtime.KeepAlive(data)
	if *exit != 0 {
		os.Exit(*exit)
	}
	if path := os.Getenv("MUTATOR_RESULT_FILE"); path != "" {
		status, err := os.ReadFile("/proc/self/status")
		if err != nil {
			panic(err)
		}
		allowed := ""
		for _, line := range strings.Split(string(status), "\n") {
			if strings.HasPrefix(line, "Cpus_allowed_list:") {
				allowed = strings.TrimSpace(strings.TrimPrefix(line, "Cpus_allowed_list:"))
			}
		}
		if allowed == "" {
			panic("нет CPU affinity")
		}
		if !reflect.DeepEqual(cpuList(allowed), cpuList(os.Getenv("MUTATOR_CPUS"))) {
			panic("ошибка привязки CPU")
		}
		cgroup, err := os.ReadFile("/proc/self/cgroup")
		if err != nil {
			panic(err)
		}
		if !strings.Contains(string(cgroup), "mutator-") {
			panic("нет cgroup задачи")
		}
		cgroupPath := ""
		for _, line := range strings.Split(string(cgroup), "\n") {
			if strings.HasPrefix(line, "0::/") {
				cgroupPath = filepath.Join("/sys/fs/cgroup", strings.TrimPrefix(line, "0::/"))
			}
		}
		limit, err := os.ReadFile(filepath.Join(cgroupPath, "memory.max"))
		if err != nil {
			panic(err)
		}
		mib, err := strconv.ParseInt(os.Getenv("MUTATOR_MEMORY_MIB"), 10, 64)
		if err != nil {
			panic(err)
		}
		if strings.TrimSpace(string(limit)) != strconv.FormatInt(mib*1024*1024, 10) {
			panic("ошибка лимита памяти")
		}
		fmt.Println("affinity", allowed, "expected", os.Getenv("MUTATOR_CPUS"), "threads", os.Getenv("MUTATOR_THREADS"))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			panic(err)
		}
		f, err := os.Create(path)
		if err != nil {
			panic(err)
		}
		err = json.NewEncoder(f).Encode(map[string]any{"counts": map[string]int{"passed": 1, "affinity_verified": 1, "memory_limit_verified": 1}})
		if err != nil {
			panic(err)
		}
		if err := f.Close(); err != nil {
			panic(err)
		}
	}
}

func cpuList(text string) []int {
	var out []int
	for _, part := range strings.Split(text, ",") {
		pair := strings.Split(part, "-")
		a, err := strconv.Atoi(pair[0])
		if err != nil {
			panic(err)
		}
		b := a
		if len(pair) == 2 {
			b, err = strconv.Atoi(pair[1])
			if err != nil {
				panic(err)
			}
		}
		for i := a; i <= b; i++ {
			out = append(out, i)
		}
	}
	sort.Ints(out)
	return out
}
