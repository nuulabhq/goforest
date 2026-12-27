package fastengine

import (
	"io/fs"
	"math"
	"os"
	"path"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

// containerMemoryLimit returns the smallest visible hard limit in bytes.
// Missing or unreadable cgroup metadata is not a reason to refuse startup.
func containerMemoryLimit() int64 {
	if runtime.GOOS != "linux" {
		return 0
	}
	return cgroupMemoryLimit(os.DirFS("/"))
}

func memoryGroup(membership string) (group string, v1 bool) {
	// On hybrid systems only one hierarchy owns the memory controller.
	for line := range strings.SplitSeq(membership, "\n") {
		id, rest, _ := strings.Cut(line, ":")
		controllers, dir, ok := strings.Cut(rest, ":")
		if !ok {
			continue
		}
		if slices.Contains(strings.Split(controllers, ","), "memory") {
			return dir, true
		}
		if id == "0" && controllers == "" {
			group = dir
		}
	}
	return group, false
}

func cgroupMemoryLimit(root fs.FS) int64 {
	membership, err := fs.ReadFile(root, "proc/self/cgroup")
	if err != nil {
		return 0
	}
	group, v1 := memoryGroup(string(membership))
	if !path.IsAbs(group) || path.Clean(group) != group {
		return 0
	}

	mounts, err := fs.ReadFile(root, "proc/self/mountinfo")
	if err != nil {
		return 0
	}
	unescape := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	var smallest int64
	for line := range strings.SplitSeq(string(mounts), "\n") {
		left, right, ok := strings.Cut(line, " - ")
		if !ok || !strings.HasPrefix(right, "cgroup") {
			continue
		}
		fields, mount := strings.Fields(left), strings.Fields(right)
		if len(fields) < 6 || len(mount) < 3 {
			continue
		}
		file := "memory.max"
		if v1 {
			if mount[0] != "cgroup" || !slices.Contains(strings.Split(mount[2], ","), "memory") {
				continue
			}
			file = "memory.limit_in_bytes"
		} else if mount[0] != "cgroup2" {
			continue
		}
		// A bind mount may expose only a subtree. Require a full directory
		// match and stop at the mount point when looking up parent limits.
		subtree, point := unescape.Replace(fields[3]), unescape.Replace(fields[4])
		if !path.IsAbs(point) || path.Clean(point) != point || !path.IsAbs(subtree) {
			continue
		}
		prefix := strings.TrimSuffix(subtree, "/")
		if group != prefix && !strings.HasPrefix(group, prefix+"/") {
			continue
		}
		for dir := path.Join(point, strings.TrimPrefix(group, prefix)); ; dir = path.Dir(dir) {
			name := strings.TrimPrefix(path.Join(dir, file), "/")
			if n := readMemoryLimit(root, name, v1); n > 0 && (smallest == 0 || n < smallest) {
				smallest = n
			}
			if dir == point {
				break
			}
		}
	}
	return smallest
}

func readMemoryLimit(root fs.FS, name string, v1 bool) int64 {
	data, err := fs.ReadFile(root, name)
	if err != nil {
		return 0
	}
	// v2 uses "max". v1 reports LONG_MAX rounded down to a page,
	// which can be up to 64 KiB on Linux.
	const unlimitedV1 = math.MaxInt64 &^ ((64 << 10) - 1)
	n, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
	if err != nil || n <= 0 || (v1 && n >= unlimitedV1) {
		return 0
	}
	return n
}
