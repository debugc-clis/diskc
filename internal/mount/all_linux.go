//go:build linux

package mount

import (
	"fmt"
	"os"
	"sort"
)

func All() ([]string, error) {
	mounts, err := readLinuxMounts()
	if err != nil {
		return nil, err
	}
	seenDevices := make(map[string]bool)
	paths := make([]string, 0, len(mounts))
	for _, mount := range mounts {
		if mount.Kind == KindRemote {
			continue
		}
		if seenDevices[mount.identity] {
			continue
		}
		seenDevices[mount.identity] = true
		paths = append(paths, mount.Path)
	}
	sort.Strings(paths)
	return paths, nil
}

func List() ([]Info, error) {
	mounts, err := readLinuxMounts()
	if err != nil {
		return nil, err
	}
	sort.Slice(mounts, func(i, j int) bool { return mounts[i].Path < mounts[j].Path })
	return mounts, nil
}

func readLinuxMounts() ([]Info, error) {
	file, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return nil, fmt.Errorf("read /proc/self/mountinfo: %w", err)
	}
	defer file.Close()
	return parseLinuxMounts(file)
}
