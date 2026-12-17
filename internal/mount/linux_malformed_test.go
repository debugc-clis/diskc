package mount

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
)

func requireMalformedInventoryError(t *testing.T, input string, count, firstLine int) string {
	t.Helper()
	mounts, err := parseLinuxMounts(strings.NewReader(input))
	if mounts != nil || err == nil {
		t.Fatalf("mounts=%+v err=%v, want nil inventory and error", mounts, err)
	}
	message := err.Error()
	for _, fragment := range []string{"/proc/self/mountinfo", fmt.Sprintf("%d malformed mount record(s) (first at line %d)", count, firstLine), "automatic mount selection stopped", "verify mountinfo access and format", "affected service's mount namespace", "verified explicit path without --all"} {
		if !strings.Contains(message, fragment) {
			t.Fatalf("error %q missing %q", message, fragment)
		}
	}
	return message
}

func TestParseLinuxInventoryRequiredFields(t *testing.T) {
	valid := "36 25 8:1 / /data rw - ext4 /dev/sda1 rw"
	for name, input := range map[string]string{
		"no separator":            "36 25 8:1 / /data rw ext4 /dev/sda1 rw",
		"missing pre fields":      "36 25 8:1 / /data - ext4 /dev/sda1 rw",
		"missing super options":   "36 25 8:1 / /data rw - ext4 /dev/sda1",
		"missing source":          "36 25 8:1 / /data rw - ext4",
		"extra post fields":       valid + " unexpected",
		"mount id":                strings.Replace(valid, "36 ", "no ", 1),
		"signed mount id":         strings.Replace(valid, "36 ", "+36 ", 1),
		"parent id":               strings.Replace(valid, "25 ", "-1 ", 1),
		"overflow id":             strings.Replace(valid, "36 ", "18446744073709551616 ", 1),
		"device major":            strings.Replace(valid, "8:1", "x:1", 1),
		"device minor":            strings.Replace(valid, "8:1", "8:x", 1),
		"device component absent": strings.Replace(valid, "8:1", "8:", 1),
		"device extra component":  strings.Replace(valid, "8:1", "8:1:2", 1),
		"relative root":           strings.Replace(valid, " / /data", " relative /data", 1),
		"NUL mount":               strings.Replace(valid, "/data", "/data\x00hidden", 1),
		"NUL root":                strings.Replace(valid, " / /data", " /root\x00hidden /data", 1),
		"relative mount":          strings.Replace(valid, "/data", "data", 1),
		"bad escape":              strings.Replace(valid, "/data", `/data\099`, 1),
		"truncated escape":        strings.Replace(valid, "/data", `/data\04`, 1),
		"bad root escape":         strings.Replace(valid, " / /data", ` /root\04 /data`, 1),
		"blank":                   "",
	} {
		t.Run(name, func(t *testing.T) {
			// In either order, no valid prefix/suffix can authorize probing a
			// possibly hidden local mount once any record is incomplete.
			for _, pair := range [][2]string{{valid, input}, {input, valid}} {
				first := 1
				if pair[0] == valid {
					first = 2
				}
				requireMalformedInventoryError(t, pair[0]+"\n"+pair[1]+"\n", 1, first)
			}
		})
	}
}

func TestParseLinuxInventoryMalformedOvermountAndExcludedRecords(t *testing.T) {
	local := linuxMountRecord(1, "/data", "ext4")
	for _, filesystem := range []string{"nfs4", "proc", "tmpfs", "futurefs"} {
		for _, suffix := range []string{"", " source"} {
			malformed := fmt.Sprintf("2 1 0:1 / /data rw - %s%s\n", filesystem, suffix)
			requireMalformedInventoryError(t, local+malformed, 1, 2)
			requireMalformedInventoryError(t, malformed+local, 1, 1)
		}
	}
}

func TestParseLinuxInventoryMalformedErrorBoundedWithoutRecordContents(t *testing.T) {
	input := linuxMountRecord(1, "/", "ext4") + strings.Repeat("secret\x1b[31m-corrupt-record\n", 300)
	message := requireMalformedInventoryError(t, input, 300, 2)
	if len(message) > 400 || strings.Contains(message, "secret") || strings.Contains(message, "\x1b") {
		t.Fatalf("unbounded or raw diagnostic: %q", message)
	}
}

func TestParseLinuxInventoryEmptyVersusExcluded(t *testing.T) {
	mounts, err := parseLinuxMounts(strings.NewReader(""))
	if mounts != nil || err == nil || !strings.Contains(err.Error(), "empty mount inventory") || !strings.Contains(err.Error(), "automatic mount selection stopped") {
		t.Fatalf("mounts=%v err=%v", mounts, err)
	}
	input := "1 0 0:1 / / rw future:tag another-unknown - tmpfs tmpfs rw\n" + linuxMountRecord(2, "/proc", "proc")
	mounts, err = parseLinuxMounts(strings.NewReader(input))
	if err != nil || len(mounts) != 0 {
		t.Fatalf("valid excluded-only inventory: mounts=%v err=%v", mounts, err)
	}
}

func TestParseLinuxInventoryExtensibleOptionalFieldsAndPaths(t *testing.T) {
	// Missing parents and future optional tags are valid. Literal nonseparator
	// whitespace in names must not be split by Unicode whitespace rules.
	input := "36 0 8:1 /root\\040dir /data\\040disk\\011tab\\012line\\134040\v\f rw future:tag unrecognized - futurefs none ro\n"
	mounts, err := parseLinuxMounts(strings.NewReader(input))
	wantPath := "/data disk\ttab\nline\\040\v\f"
	if err != nil || len(mounts) != 1 || mounts[0].Path != wantPath || !mounts[0].ReadOnly {
		t.Fatalf("mounts=%+v err=%v", mounts, err)
	}
}

func TestParseLinuxInventoryReadFailureAfterMalformedRecord(t *testing.T) {
	sentinel := errors.New("injected read failure")
	reader := io.MultiReader(strings.NewReader("corrupt record\n"), linuxInventoryErrorReader{err: sentinel})
	mounts, err := parseLinuxMounts(reader)
	if mounts != nil || !errors.Is(err, sentinel) {
		t.Fatalf("mounts=%v err=%v; want original reader error", mounts, err)
	}
}
