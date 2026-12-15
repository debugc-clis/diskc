package mount

import (
	"bufio"
	"fmt"
	"io"
	"strings"
)

// parseLinuxMounts is portable so mountinfo fixtures can be checked without
// mounting filesystems or requiring a Linux host.
func parseLinuxMounts(reader io.Reader) ([]Info, error) {
	pathCounts := make(map[string]int)
	mounts := make([]Info, 0)
	scanner := bufio.NewScanner(reader)
	for scanner.Scan() {
		fields := strings.SplitN(scanner.Text(), " - ", 2)
		if len(fields) != 2 {
			continue
		}
		pre := strings.Fields(fields[0])
		post := strings.Fields(fields[1])
		if len(pre) < 6 || len(post) < 2 {
			continue
		}
		mountPath := unescape(pre[4])
		if mountPath == "" {
			continue
		}
		// Even excluded pseudo and memory mounts can hide a reportable mount
		// at the same path or below it. Count them before filtering.
		pathCounts[mountPath]++
		kind := Classify(post[0])
		if kind == KindPseudo || kind == KindMemory {
			continue
		}
		readOnly := hasOption(pre[5], "ro")
		if len(post) > 2 {
			readOnly = readOnly || hasOption(post[2], "ro")
		}
		mounts = append(mounts, Info{
			Source:   unescape(post[1]),
			Path:     mountPath,
			Type:     post[0],
			Kind:     kind,
			ReadOnly: readOnly,
			identity: pre[2],
		})
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}

	// Mountinfo order and mount IDs do not establish visibility. A stacked
	// ancestor can also hide a deeper mount. Until topology is resolved, fail
	// before List or All can hand any ambiguous path to capacity/scan code.
	stacked := make(map[string]bool)
	for _, item := range mounts {
		for ancestor := item.Path; ; {
			if pathCounts[ancestor] > 1 {
				stacked[ancestor] = true
			}
			separator := strings.LastIndex(ancestor, "/")
			if separator < 0 || ancestor == "/" {
				break
			}
			if separator == 0 {
				ancestor = "/"
			} else {
				ancestor = ancestor[:separator]
			}
		}
	}
	if len(stacked) > 0 {
		firstPath := ""
		for mountPath := range stacked {
			if firstPath == "" || mountPath < firstPath {
				firstPath = mountPath
			}
		}
		return nil, fmt.Errorf("read /proc/self/mountinfo: ambiguous stacked mount visibility at %d mount path(s) (first: %s); automatic mount selection stopped; verify mount topology in the affected service's mount namespace, then inspect a verified explicit path without --all", len(stacked), firstPath)
	}
	return mounts, nil
}
