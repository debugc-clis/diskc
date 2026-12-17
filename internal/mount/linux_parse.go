package mount

import (
	"bufio"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// parseLinuxMounts is portable so mountinfo fixtures can be checked without
// mounting filesystems or requiring a Linux host.
func parseLinuxMounts(reader io.Reader) ([]Info, error) {
	pathCounts := make(map[string]int)
	mounts := make([]Info, 0)
	line, malformed, firstMalformed := 0, 0, 0
	scanner := bufio.NewScanner(reader)
	for scanner.Scan() {
		line++
		fields := strings.SplitN(scanner.Text(), " - ", 2)
		var pre, post []string
		if len(fields) == 2 {
			// Kernel mountinfo separates fields with ASCII spaces. Other
			// whitespace (for example a vertical tab in a filename) is data.
			pre = strings.FieldsFunc(fields[0], func(r rune) bool { return r == ' ' })
			post = strings.FieldsFunc(fields[1], func(r rune) bool { return r == ' ' })
		}
		if !validLinuxMountFields(pre, post) {
			malformed++
			if firstMalformed == 0 {
				firstMalformed = line
			}
			continue
		}
		mountPath := unescape(pre[4])
		// Even excluded pseudo and memory mounts can hide a reportable mount
		// at the same path or below it. Count them before filtering.
		pathCounts[mountPath]++
		kind := Classify(post[0])
		if kind == KindPseudo || kind == KindMemory {
			continue
		}
		readOnly := hasOption(pre[5], "ro") || hasOption(post[2], "ro")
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

	if malformed > 0 {
		return nil, fmt.Errorf("read /proc/self/mountinfo: %d malformed mount record(s) (first at line %d); automatic mount selection stopped; verify mountinfo access and format in the affected service's mount namespace, then inspect a verified explicit path without --all", malformed, firstMalformed)
	}
	if line == 0 {
		return nil, fmt.Errorf("read /proc/self/mountinfo: empty mount inventory; automatic mount selection stopped; verify mountinfo access in the affected service's mount namespace, then inspect a verified explicit path without --all")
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

// Validate only the required record shape. Optional tags are extensible and a
// parent outside the process root legitimately has no corresponding record.
func validLinuxMountFields(pre, post []string) bool {
	if len(pre) < 6 || len(post) != 3 || !linuxMountNumber(pre[0]) || !linuxMountNumber(pre[1]) {
		return false
	}
	device := strings.Split(pre[2], ":")
	if len(device) != 2 || !linuxMountNumber(device[0]) || !linuxMountNumber(device[1]) {
		return false
	}
	return validLinuxMountPath(pre[3]) && validLinuxMountPath(pre[4])
}

func linuxMountNumber(value string) bool {
	if value == "" {
		return false
	}
	for _, digit := range value {
		if digit < '0' || digit > '9' {
			return false
		}
	}
	_, err := strconv.ParseUint(value, 10, 64)
	return err == nil
}

func validLinuxMountPath(value string) bool {
	if !strings.HasPrefix(value, "/") || strings.IndexByte(value, 0) >= 0 {
		return false
	}
	// These four escapes are emitted by mountinfo for spaces, tabs, newlines
	// and backslashes. Decode in one pass so a literal \134040 remains literal.
	for index := 0; index < len(value); index++ {
		if value[index] != '\\' {
			continue
		}
		if index+3 >= len(value) {
			return false
		}
		switch value[index+1 : index+4] {
		case "040", "011", "012", "134":
			index += 3
		default:
			return false
		}
	}
	return true
}
