package infrastructure

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/plehanov/mutator/internal/domain"
)

func validToolAlias(s string) bool {
	return strings.HasPrefix(s, "@") && safeID.MatchString(strings.TrimPrefix(s, "@"))
}

func resolveTools(c Config, j Job, result string, cores []Core) ([]string, []string, error) {
	t := domain.EffectiveTools(c, j)
	if j.Toolchain != "" && j.Tools == nil {
		if _, exists := c.Toolchains[j.Toolchain]; !exists {
			return nil, nil, fmt.Errorf("unknown toolchain: %s", j.Toolchain)
		}
	}
	for name, path := range t.Executables {
		if !safeID.MatchString(name) || !filepath.IsAbs(path) {
			return nil, nil, errors.New("tool executable paths must be absolute")
		}
	}
	for _, path := range t.PathDirs {
		if !filepath.IsAbs(path) || strings.Contains(path, ":") {
			return nil, nil, errors.New("tool path_dirs must contain absolute directories without ':'")
		}
	}
	command := append([]string(nil), j.Command...)
	for i, arg := range command {
		threads := j.Threads
		if threads == 0 {
			threads = j.Cores
		}
		arg = strings.ReplaceAll(arg, "{{threads}}", fmt.Sprint(threads))
		arg = strings.ReplaceAll(arg, "{{cores}}", fmt.Sprint(j.Cores))
		command[i] = arg
		if validToolAlias(arg) {
			path, exists := t.Executables[strings.TrimPrefix(arg, "@")]
			if !exists {
				return nil, nil, fmt.Errorf("unconfigured tool: %s", arg)
			}
			command[i] = path
		}
	}
	info, err := os.Stat(command[0])
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return nil, nil, fmt.Errorf("command is not an executable file: %s", command[0])
	}
	if info, err := os.Stat(j.Dir); err != nil || !info.IsDir() {
		return nil, nil, fmt.Errorf("working directory does not exist: %s", j.Dir)
	}
	envJob := j
	envJob.Env = map[string]string{}
	for k, v := range t.Env {
		envJob.Env[k] = v
	}
	for k, v := range j.Env {
		envJob.Env[k] = v
	}
	if len(t.PathDirs) > 0 {
		base := os.Getenv("PATH")
		if explicit, ok := envJob.Env["PATH"]; ok {
			base = explicit
		}
		envJob.Env["PATH"] = strings.Join(t.PathDirs, ":") + ":" + base
	}
	if err := validateJob(envJob); err != nil {
		return nil, nil, err
	}
	return command, environment(envJob, result, cores), nil
}
