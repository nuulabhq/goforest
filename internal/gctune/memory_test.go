package gctune

import (
	"math"
	"runtime/debug"
	"testing"
	"testing/fstest"
)

func TestCgroupMemoryLimit(t *testing.T) {
	const v2 = "255 254 0:32 / /sys/fs/cgroup ro,nosuid - cgroup2 cgroup rw,nsdelegate\n"
	const v1 = "36 35 0:30 /team /sys/fs/cgroup/memory rw shared:7 - cgroup cgroup rw,memory,cpu\n"
	for _, tc := range []struct {
		name, group, mounts string
		limits              map[string]string
		want                int64
	}{
		{"container root", "0::/\n", v2, map[string]string{
			"sys/fs/cgroup/memory.max":  "805306368\n",
			"sys/fs/cgroup/memory.high": "4096",
		}, 768 << 20},
		{"parent tighter", "0::/services/forest:api", v2, map[string]string{
			"sys/fs/cgroup/memory.max":                     "max",
			"sys/fs/cgroup/services/memory.max":            "104857600",
			"sys/fs/cgroup/services/forest:api/memory.max": "209715200",
		}, 100 << 20},
		{"leaf tighter", "0::/app", v2, map[string]string{
			"sys/fs/cgroup/memory.max":     "209715200",
			"sys/fs/cgroup/app/memory.max": "104857600",
		}, 100 << 20},
		{"unlimited leaf", "0::/a/b", v2, map[string]string{
			"sys/fs/cgroup/a/b/memory.max": "max",
			"sys/fs/cgroup/memory.max":     "209715200",
		}, 200 << 20},
		{"v1 controller on hybrid host", "0::/\n4:cpu,memory:/team/api\n", v2 + v1, map[string]string{
			"sys/fs/cgroup/memory.max":                       "1000",
			"sys/fs/cgroup/memory/memory.limit_in_bytes":     "9223372036854771712",
			"sys/fs/cgroup/memory/api/memory.limit_in_bytes": "209715200",
			"sys/fs/cgroup/memory.limit_in_bytes":            "1000",
		}, 200 << 20},
		{"escaped subtree mount", "0::/our group/app", `1 2 3 /our\040group /mount\040point ro - cgroup2 none rw`, map[string]string{
			"mount point/app/memory.max": "123456",
		}, 123456},
		{"v1 unlimited", "4:memory:/team", v1, map[string]string{
			"sys/fs/cgroup/memory/memory.limit_in_bytes": "9223372036854771712",
		}, 0},
		{"v1 unlimited 64 KiB pages", "4:memory:/team", v1, map[string]string{
			"sys/fs/cgroup/memory/memory.limit_in_bytes": "9223372036854710272",
		}, 0},
		{"v2 unlimited", "0::/", v2, map[string]string{"sys/fs/cgroup/memory.max": "max"}, 0},
		{"unrelated subtree", "1:memory:/team2", v1, map[string]string{
			"sys/fs/cgroup/memory/memory.limit_in_bytes": "4096",
		}, 0},
		{"outside mount", "0::/../another", v2, map[string]string{"sys/fs/cgroup/memory.max": "4096"}, 0},
		{"bad data", "0::/a/b/c", v2, map[string]string{
			"sys/fs/cgroup/a/b/c/memory.max": "0",
			"sys/fs/cgroup/a/b/memory.max":   "-1",
			"sys/fs/cgroup/a/memory.max":     "18446744073709551615",
			"sys/fs/cgroup/memory.max":       "unknown",
		}, 0},
		{"missing metadata", "", "", nil, 0},
		{"missing files", "0::/container", v2, nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := fstest.MapFS{}
			if tc.group != "" {
				files["proc/self/cgroup"] = &fstest.MapFile{Data: []byte(tc.group)}
			}
			if tc.mounts != "" {
				files["proc/self/mountinfo"] = &fstest.MapFile{Data: []byte(tc.mounts)}
			}
			for file, value := range tc.limits {
				files[file] = &fstest.MapFile{Data: []byte(value)}
			}
			if got := cgroupMemoryLimit(files); got != tc.want {
				t.Fatalf("got %d, want %d", got, tc.want)
			}
		})
	}
}

func TestAutoMemoryLimit(t *testing.T) {
	const unlimited = math.MaxInt64
	const capBytes = 768 << 20
	const target = capBytes * 9 / 10
	const largeTarget = (1 << 60) * 9 / 10
	prev := debug.SetMemoryLimit(-1)
	t.Cleanup(func() { debug.SetMemoryLimit(prev) })
	for _, tc := range []struct {
		name, env                        string
		engine                           Config
		current, detected, want, applied int64
	}{
		{"default", "", Config{}, unlimited, capBytes, target, target},
		{"explicit only", "", Config{MemoryLimit: 512 << 20}, unlimited, 0, 512 << 20, 512 << 20},
		{"explicit smaller", "", Config{MemoryLimit: 512 << 20}, unlimited, capBytes, 512 << 20, 512 << 20},
		{"container smaller", "", Config{MemoryLimit: 1 << 30}, unlimited, capBytes, target, target},
		{"respect tighter runtime", "", Config{MemoryLimit: 512 << 20}, 128 << 20, capBytes, 128 << 20, 0},
		{"tighten runtime", "", Config{MemoryLimit: 512 << 20}, 1 << 30, capBytes, 512 << 20, 512 << 20},
		{"environment overrides explicit", "off", Config{MemoryLimit: 512 << 20}, unlimited, capBytes, unlimited, 0},
		{"no cap", "", Config{}, unlimited, 0, unlimited, 0},
		{"opt out", "", Config{DisableAutoMemoryLimit: true}, unlimited, capBytes, unlimited, 0},
		{"environment", "600MiB", Config{}, 600 << 20, capBytes, 600 << 20, 0},
		{"environment off", "off", Config{}, unlimited, capBytes, unlimited, 0},
		{"app lower", "", Config{}, 512 << 20, capBytes, 512 << 20, 0},
		{"app higher", "", Config{}, 1 << 30, capBytes, 1 << 30, 0},
		{"independent GC setting", "", Config{GCPercent: -1}, unlimited, capBytes, target, target},
		{"large finite cap", "", Config{}, unlimited, 1 << 60, largeTarget, largeTarget},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GOMEMLIMIT", tc.env)
			debug.SetMemoryLimit(tc.current)
			container, applied := tc.engine.tuneMemoryLimit(func() int64 { return tc.detected })
			if got := debug.SetMemoryLimit(-1); got != tc.want || applied != tc.applied {
				t.Fatalf("got %d (applied %d), want %d (applied %d)", got, applied, tc.want, tc.applied)
			}
			if applied != 0 && container != tc.detected {
				t.Fatal("incorrect detected limit for startup log")
			}
			if _, second := tc.engine.tuneMemoryLimit(func() int64 { return tc.detected }); second != 0 {
				t.Fatal("second listener changed the memory limit")
			}
		})
	}
}
