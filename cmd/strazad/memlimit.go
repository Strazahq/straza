package main

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
)

// cgroupV1Unlimited is the smallest cgroup v1 memory.limit_in_bytes that
// means no limit. The kernel answers about 1<<63 rounded to a page there.
const cgroupV1Unlimited = 1 << 60

// setMemoryLimit sets Go's memory limit to four fifths of the memory limit
// on strazad's own cgroup, read from the files at procCgroup and under
// cgroupRoot, and logs that once. It changes and logs nothing when
// GOMEMLIMIT holds a value, because Go applied that value, or when no limit
// is found. An empty GOMEMLIMIT counts as not set, as Go applies nothing for
// it. Without a limit, Go plans its next collection by heap growth alone and
// can plan it above the container's limit, where the kernel kills strazad.
func setMemoryLimit(log *slog.Logger, procCgroup, cgroupRoot string) {
	if os.Getenv("GOMEMLIMIT") != "" {
		return
	}
	limit, ok := cgroupMemoryLimit(procCgroup, cgroupRoot)
	if !ok {
		return
	}
	goLimit := limit / 5 * 4 // limit*4 can overflow on a limit near the int64 range
	debug.SetMemoryLimit(goLimit)
	log.Info("strazad found a memory limit on its container or service and set Go's memory limit to four fifths of it, "+
		"so memory is collected before that limit is reached. Set GOMEMLIMIT to choose another value.",
		"limitBytes", limit, "goLimitBytes", goLimit)
}

// cgroupMemoryLimit answers the memory limit in bytes on the cgroup that the
// file at procCgroup names, read under cgroupRoot, and false when there is
// none. On cgroup v2 it is the smallest memory.max from the cgroup up to the
// root. On v1 it is the memory controller's memory.limit_in_bytes, or the
// one at the mount's top, which a container sees as its own. A host that
// mounts both keeps memory on v1, so v1 is read when v2 names no limit. A
// file it cannot read or parse means no limit, never an error.
func cgroupMemoryLimit(procCgroup, cgroupRoot string) (int64, bool) {
	raw, err := os.ReadFile(procCgroup) // #nosec G304 -- the process's own cgroup file
	if err != nil {
		return 0, false
	}
	root := filepath.Clean(cgroupRoot)
	v1Path, v1 := "", false
	for line := range strings.Lines(string(raw)) {
		line = strings.TrimSpace(line)
		if path, ok := strings.CutPrefix(line, "0::"); ok {
			if limit, found := cgroupV2Limit(root, path); found {
				return limit, true
			}
			continue
		}
		parts := strings.SplitN(line, ":", 3)
		if !v1 && len(parts) == 3 && slices.Contains(strings.Split(parts[1], ","), "memory") {
			v1Path, v1 = parts[2], true
		}
	}
	if !v1 {
		return 0, false
	}
	return cgroupV1Limit(filepath.Join(root, "memory"), v1Path)
}

// cgroupV2Limit answers the smallest memory.max in the directory of the
// cgroup path under root and in each parent up to root. A level without the
// file or with max sets no limit.
func cgroupV2Limit(root, path string) (int64, bool) {
	if !cgroupPathInside(path) {
		return 0, false
	}
	var smallest int64
	for dir := filepath.Join(root, path); ; dir = filepath.Dir(dir) {
		v, found, err := readCgroupLimit(filepath.Join(dir, "memory.max"))
		if err != nil {
			return 0, false
		}
		if found && (smallest == 0 || v < smallest) {
			smallest = v
		}
		if dir == root || dir == filepath.Dir(dir) {
			break
		}
	}
	return smallest, smallest > 0
}

// cgroupV1Limit answers memory.limit_in_bytes of the cgroup path under the
// v1 memory mount, or of the mount's top when the path has no directory
// there, and false for a value of cgroupV1Unlimited or more.
func cgroupV1Limit(mount, path string) (int64, bool) {
	if !cgroupPathInside(path) {
		return 0, false
	}
	v, found, err := readCgroupLimit(filepath.Join(mount, path, "memory.limit_in_bytes"))
	if err == nil && !found {
		v, found, err = readCgroupLimit(filepath.Join(mount, "memory.limit_in_bytes"))
	}
	if err != nil || !found || v >= cgroupV1Unlimited {
		return 0, false
	}
	return v, true
}

// cgroupPathInside reports whether a cgroup path from the process's cgroup
// file stays under the cgroup root once it is joined to it.
func cgroupPathInside(path string) bool {
	return strings.HasPrefix(path, "/") && !slices.Contains(strings.Split(path, "/"), "..")
}

// readCgroupLimit reads one memory limit file: found is false when the file
// does not exist or holds max, and any other read error or a value that is
// not a positive number is an error.
func readCgroupLimit(path string) (v int64, found bool, err error) {
	raw, err := os.ReadFile(path) // #nosec G304 -- a cgroup file under the cgroup root
	if errors.Is(err, fs.ErrNotExist) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	s := strings.TrimSpace(string(raw))
	if s == "max" {
		return 0, false, nil
	}
	v, err = strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, false, err
	}
	if v <= 0 {
		return 0, false, errors.New("cgroup: memory limit is not positive")
	}
	return v, true, nil
}
