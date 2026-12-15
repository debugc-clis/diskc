package mount

import (
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"
)

func linuxMountRecord(id int, mountPath, filesystemType string) string {
	return fmt.Sprintf("%d 1 8:%d / %s rw - %s source-%d rw\n", id, id, mountPath, filesystemType, id)
}

func requireStackedInventoryError(t *testing.T, input string, count int, firstPath string) string {
	t.Helper()
	mounts, err := parseLinuxMounts(strings.NewReader(input))
	if err == nil || mounts != nil {
		t.Fatalf("ambiguous inventory must return nil mounts and error; mounts=%+v err=%v", mounts, err)
	}
	message := err.Error()
	for _, fragment := range []string{
		"/proc/self/mountinfo",
		"ambiguous stacked mount visibility",
		fmt.Sprintf("at %d mount path(s) (first: %s)", count, firstPath),
		"automatic mount selection stopped",
		"verify mount topology",
		"affected service's mount namespace",
		"verified explicit path without --all",
	} {
		if !strings.Contains(message, fragment) {
			t.Fatalf("error %q missing %q", message, fragment)
		}
	}
	return message
}

func TestParseLinuxInventoryPreservesOrdinaryMounts(t *testing.T) {
	input := "36 25 8:1 / / rw,relatime - ext4 /dev/sda1 rw\n" +
		"37 25 8:2 / /data\\040disk ro,nosuid - xfs /dev/sdb1 rw\n" +
		"39 25 0:42 / /backup rw - nfs4 server:/backup rw\n" +
		"38 25 0:5 / /proc rw,nosuid - proc proc rw\n" +
		"40 25 0:6 / /memory rw - tmpfs tmpfs rw\n" +
		"41 25 8:3 / /superblock-ro rw,errors=remount-ro - ext4 /dev/sdc1 ro\n" +
		"42 25 0:9 / /container rw - overlay overlay rw\n" +
		"43 25 0:10 / /unknown rw - futurefs none rw\n"
	mounts, err := parseLinuxMounts(strings.NewReader(input))
	if err != nil {
		t.Fatal(err)
	}
	want := []Info{
		{Source: "/dev/sda1", Path: "/", Type: "ext4", Kind: KindLocal, identity: "8:1"},
		{Source: "/dev/sdb1", Path: "/data disk", Type: "xfs", Kind: KindLocal, ReadOnly: true, identity: "8:2"},
		{Source: "server:/backup", Path: "/backup", Type: "nfs4", Kind: KindRemote, identity: "0:42"},
		{Source: "/dev/sdc1", Path: "/superblock-ro", Type: "ext4", Kind: KindLocal, ReadOnly: true, identity: "8:3"},
		{Source: "overlay", Path: "/container", Type: "overlay", Kind: KindContainer, identity: "0:9"},
		{Source: "none", Path: "/unknown", Type: "futurefs", Kind: KindUnknown, identity: "0:10"},
	}
	if !reflect.DeepEqual(mounts, want) {
		t.Fatalf("mounts=%+v; want %+v", mounts, want)
	}
}

func TestParseLinuxInventoryRejectsStackedCandidatesInEitherOrder(t *testing.T) {
	for _, firstType := range []string{"ext4", "nfs4", "overlay", "futurefs", "proc", "tmpfs"} {
		for _, secondType := range []string{"ext4", "nfs4", "overlay", "futurefs", "proc", "tmpfs"} {
			if (firstType == "proc" || firstType == "tmpfs") && (secondType == "proc" || secondType == "tmpfs") {
				continue
			}
			t.Run(firstType+"-"+secondType, func(t *testing.T) {
				// Deliberately decreasing IDs: neither largest ID nor first record
				// is evidence of which mount is visible.
				input := linuxMountRecord(99, "/data", firstType) + linuxMountRecord(3, "/data", secondType)
				requireStackedInventoryError(t, input, 1, "/data")
			})
		}
	}
}

func TestParseLinuxInventoryRejectsHiddenDescendantsInEveryOrder(t *testing.T) {
	for _, ancestorTypes := range [][2]string{{"ext4", "nfs4"}, {"proc", "tmpfs"}, {"tmpfs", "proc"}} {
		records := []string{
			linuxMountRecord(99, "/data", ancestorTypes[0]),
			linuxMountRecord(3, "/data", ancestorTypes[1]),
			linuxMountRecord(8, "/data/child", "ext4"),
		}
		for _, order := range [][3]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}} {
			t.Run(fmt.Sprintf("%s-%s-%v", ancestorTypes[0], ancestorTypes[1], order), func(t *testing.T) {
				requireStackedInventoryError(t, records[order[0]]+records[order[1]]+records[order[2]], 1, "/data")
			})
		}
	}
}

func TestParseLinuxInventoryRootStackAffectsAllCandidates(t *testing.T) {
	input := linuxMountRecord(1, "/", "tmpfs") + linuxMountRecord(2, "/", "proc") + linuxMountRecord(3, "/data", "xfs")
	requireStackedInventoryError(t, input, 1, "/")
}

func TestParseLinuxInventoryIgnoresUnrelatedExcludedStacks(t *testing.T) {
	input := linuxMountRecord(1, "/", "ext4") +
		linuxMountRecord(2, "/data", "proc") + linuxMountRecord(3, "/data", "tmpfs") +
		linuxMountRecord(4, "/database", "xfs") +
		linuxMountRecord(5, "/database/hidden", "proc") + linuxMountRecord(6, "/database/hidden", "tmpfs")
	mounts, err := parseLinuxMounts(strings.NewReader(input))
	if err != nil {
		t.Fatal(err)
	}
	if len(mounts) != 2 || mounts[0].Path != "/" || mounts[1].Path != "/database" {
		t.Fatalf("unrelated excluded stacks changed mounts: %+v", mounts)
	}
}

func TestParseLinuxInventoryDecodedPathsAndComponentBoundaries(t *testing.T) {
	input := linuxMountRecord(1, `/data\040disk`, "proc") + linuxMountRecord(2, `/data\040disk`, "tmpfs") +
		linuxMountRecord(3, `/data\040disk/child`, "xfs")
	requireStackedInventoryError(t, input, 1, "/data disk")

	// A literal escaped backslash followed by 040 is distinct from a space.
	input = linuxMountRecord(1, `/data\040disk`, "proc") + linuxMountRecord(2, `/data\040disk`, "tmpfs") +
		linuxMountRecord(3, `/data\134040disk/child`, "xfs")
	mounts, err := parseLinuxMounts(strings.NewReader(input))
	if err != nil || len(mounts) != 1 || mounts[0].Path != `/data\040disk/child` {
		t.Fatalf("distinct decoded paths confused: mounts=%+v err=%v", mounts, err)
	}
}

func TestParseLinuxInventoryStackErrorIsBoundedAndDeterministic(t *testing.T) {
	var input strings.Builder
	for index := 299; index >= 0; index-- {
		mountPath := fmt.Sprintf("/stack-%03d", index)
		input.WriteString(linuxMountRecord(2*index+1, mountPath, "ext4"))
		input.WriteString(linuxMountRecord(2*index+2, mountPath, "nfs4"))
	}
	message := requireStackedInventoryError(t, input.String(), 300, "/stack-000")
	if strings.Contains(message, "/stack-001") || len(message) > 500 {
		t.Fatalf("unbounded stacked mount error (%d bytes): %q", len(message), message)
	}
}

func TestParseLinuxInventoryStackErrorRetainsRawControlPath(t *testing.T) {
	input := linuxMountRecord(1, `/data\011disk\012name\134tail`, "ext4") +
		linuxMountRecord(2, `/data\011disk\012name\134tail`, "tmpfs")
	requireStackedInventoryError(t, input, 1, "/data\tdisk\nname\\tail")
}

type linuxInventoryErrorReader struct {
	err error
}

func (reader linuxInventoryErrorReader) Read([]byte) (int, error) {
	return 0, reader.err
}

func TestParseLinuxInventoryReadErrorsReturnNoPartialMounts(t *testing.T) {
	sentinel := errors.New("injected mountinfo read failure")
	prefix := linuxMountRecord(1, "/", "ext4")
	for _, reader := range []io.Reader{
		io.MultiReader(strings.NewReader(prefix), linuxInventoryErrorReader{err: sentinel}),
		io.MultiReader(strings.NewReader(prefix+linuxMountRecord(2, "/", "nfs4")), linuxInventoryErrorReader{err: sentinel}),
	} {
		mounts, err := parseLinuxMounts(reader)
		if mounts != nil || !errors.Is(err, sentinel) {
			t.Fatalf("reader error must return no partial selection: mounts=%+v err=%v", mounts, err)
		}
	}
	mounts, err := parseLinuxMounts(strings.NewReader(prefix + strings.Repeat("x", 70*1024)))
	if mounts != nil || err == nil || !strings.Contains(err.Error(), "token too long") {
		t.Fatalf("scanner limit must return no partial selection: mounts=%+v err=%v", mounts, err)
	}
}

func TestParseLinuxInventoryMalformedRecordsKeepExistingBehavior(t *testing.T) {
	input := "not a mountinfo record\n1 2 3 - ext4 source rw\n" + linuxMountRecord(1, "/", "ext4")
	mounts, err := parseLinuxMounts(strings.NewReader(input))
	if err != nil || len(mounts) != 1 || mounts[0].Path != "/" {
		t.Fatalf("malformed record behavior changed: mounts=%+v err=%v", mounts, err)
	}
}
