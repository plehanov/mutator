package infrastructure

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/plehanov/mutator/internal/domain"
)

func decodeFile(path string, dst any) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	d := json.NewDecoder(io.LimitReader(f, 64*1024*1024+1))
	d.DisallowUnknownFields()
	if err := d.Decode(dst); err != nil {
		var typeError *json.UnmarshalTypeError
		if _, catalog := dst.(*domain.Catalog); catalog && errors.As(err, &typeError) &&
			(strings.TrimPrefix(typeError.Field, "Catalog.") == "groups" ||
				typeError.Type == reflect.TypeOf(domain.Selection{})) {
			return fmt.Errorf("%s: catalog.groups must be an object mapping group names to selection objects; example: "+
				`{"groups":{"smoke":{"tests":["job-a"]}}}; arrays are not group definitions: %w`, path, err)
		}
		return fmt.Errorf("%s: %w", path, err)
	}
	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		return fmt.Errorf("%s: trailing data or file too large", path)
	}
	return nil
}

func loadConfig(path string) (Config, error) {
	c := Config{MaxParallel: 64, InitialParallel: 1, TuneWindowSec: 30, MaxCoreBusy: 40, MaxCPUBusy: 95, MaxMemoryPSI: 5, PollMS: 1000, LogLimitMiB: 32, ReserveCores: 1, SystemReserveMiB: 2048}
	if err := decodeFile(path, &c); err != nil {
		return c, err
	}
	if c.AffinityMode == "" {
		c.AffinityMode = "cpuset"
	}
	if c.AffinityMode != "cpuset" && c.AffinityMode != "process" {
		return c, errors.New("affinity_mode must be cpuset or process")
	}
	if c.MutationBuildCacheScope != "" && !domain.SafeID(c.MutationBuildCacheScope) {
		return c, errors.New("mutation_build_cache_scope must be a safe ID")
	}
	if c.Version != 1 || c.MemoryMiB < 64 || c.MemoryMiB > 1<<40 ||
		c.SystemReserveMiB < 64 || c.SystemReserveMiB > 1<<40 ||
		c.ReserveCores < 0 || c.MaxParallel < 1 || c.MaxParallel > 4096 ||
		c.InitialParallel < 1 || c.InitialParallel > c.MaxParallel || c.TuneWindowSec < 5 || c.TuneWindowSec > 3600 ||
		c.MaxCoreBusy <= 0 || c.MaxCoreBusy > 100 ||
		c.MaxCPUBusy <= 0 || c.MaxCPUBusy > 100 ||
		c.MaxMemoryPSI <= 0 || c.MaxMemoryPSI > 100 ||
		c.PollMS < 100 || c.PollMS > 60000 ||
		c.LogLimitMiB < 1 || c.LogLimitMiB > 1024 {
		return c, errors.New("invalid host limits or version (expected version 1)")
	}
	if c.StateDir == "" {
		c.StateDir = "../out"
	}
	if !filepath.IsAbs(c.StateDir) {
		var err error
		c.StateDir, err = filepath.Abs(filepath.Join(filepath.Dir(path), c.StateDir))
		if err != nil {
			return c, err
		}
	}
	if c.CgroupParent == "self" {
		var err error
		c.CgroupParent, err = currentCgroup()
		if err != nil {
			return c, err
		}
	}
	if !filepath.IsAbs(c.CgroupParent) {
		return c, errors.New("cgroup_parent must be absolute or self; ~ is not expanded")
	}
	c.StateDir, c.CgroupParent = filepath.Clean(c.StateDir), filepath.Clean(c.CgroupParent)
	if !domain.Within("/sys/fs/cgroup", c.CgroupParent) || c.CgroupParent == "/sys/fs/cgroup" {
		return c, errors.New("cgroup_parent must be delegated below /sys/fs/cgroup, not the root")
	}
	return c, nil
}

func atomicJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return atomicBytes(path, append(b, '\n'))
}

func atomicBytes(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".write-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	ce := f.Close()
	if err == nil {
		err = ce
	}
	if err != nil {
		return err
	}
	if err = os.Rename(f.Name(), path); err != nil {
		return err
	}
	d, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
