package forest

import (
	"path/filepath"

	"golang.org/x/sys/windows"
)

func availableDiskBytes(dir string) (uint64, error) {
	// Resolve the default "/" against the current drive.
	path, err := filepath.Abs(dir)
	if err != nil {
		return 0, err
	}
	// A UNC share must end with a backslash for GetDiskFreeSpaceEx.
	if filepath.VolumeName(path) == path {
		path += `\`
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	var available uint64
	// Use caller-available bytes so the health check respects disk quotas.
	if err := windows.GetDiskFreeSpaceEx(name, &available, nil, nil); err != nil {
		return 0, err
	}
	return available, nil
}
