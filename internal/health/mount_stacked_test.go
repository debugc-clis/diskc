package health

import (
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"
)

func TestMountFindingsStackedMountsWithholdConcreteState(t *testing.T) {
	for _, tt := range []struct {
		name, path, root, lowerType, lowerOptions, upperType, upperOptions string
	}{
		{"hidden read-only overlay", "/data", "/data/db", "overlay", "ro", "ext4", "rw"},
		{"hidden writable layer", "/data", "/data", "ext4", "rw", "overlay", "ro"},
		{"hidden copy-on-write", "/data", "/data/db", "btrfs", "rw", "xfs", "rw"},
		{"same state still ambiguous", "/data", "/data/db", "ext4", "rw", "ext4", "rw"},
		{"root stack", "/", "/data/db", "zfs", "ro", "ext4", "rw"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// IDs deliberately decrease from lower to upper. Neither IDs nor
			// record order are reliable substitutes for visible-mount selection.
			lower := fmt.Sprintf("90 1 8:1 / %s %s - %s /dev/lower %s\n", tt.path, tt.lowerOptions, tt.lowerType, tt.lowerOptions)
			upper := fmt.Sprintf("20 90 8:2 / %s %s - %s /dev/upper %s\n", tt.path, tt.upperOptions, tt.upperType, tt.upperOptions)
			var want []Finding
			for i, table := range []string{lower + upper, upper + lower} {
				got := mountFindingsFrom(strings.NewReader(table), tt.root)
				requireMountInspection(t, got, "partial", "stacked mounts at 1 matching mount path(s)", "first path "+tt.path, "mount selection is ambiguous")
				if i == 0 {
					want = got
				} else if !reflect.DeepEqual(got, want) {
					t.Fatalf("record order changed warning: got %#v want %#v", got, want)
				}
			}
		})
	}
}

func TestMountFindingsAncestorStackCanHideDeeperMount(t *testing.T) {
	records := []string{
		"90 1 8:1 / /data rw - ext4 /dev/lower rw\n",
		"20 90 8:2 / /data rw - xfs /dev/upper rw\n",
		"30 90 0:3 / /data/db ro - overlay overlay ro\n",
	}
	var want []Finding
	for _, order := range [][3]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}} {
		table := records[order[0]] + records[order[1]] + records[order[2]]
		got := mountFindingsFrom(strings.NewReader(table), "/data/db/logs")
		requireMountInspection(t, got, "partial", "first path /data", "mount selection is ambiguous")
		if want == nil {
			want = got
		} else if !reflect.DeepEqual(got, want) {
			t.Fatalf("order %v changed warning: %#v", order, got)
		}
	}
}

func TestMountFindingsUnrelatedStacksDoNotAffectSelection(t *testing.T) {
	for _, path := range []string{"/other", "/database", "/data/db/child"} {
		t.Run(path, func(t *testing.T) {
			table := "1 0 8:1 / / rw - ext4 /dev/root rw\n" +
				"2 1 8:2 / /data ro - xfs /dev/data ro\n" +
				fmt.Sprintf("3 1 0:3 / %s ro - overlay overlay ro\n4 3 0:4 / %s rw - btrfs /dev/other rw\n", path, path)
			got := mountFindingsFrom(strings.NewReader(table), "/data/db")
			want := []Finding{{Severity: "critical", Kind: "read-only-mount", Message: "/data is mounted read-only (xfs)"}}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("unrelated stack changed selected mount: got %#v want %#v", got, want)
			}
		})
	}
}

func TestMountFindingsStackedPathsAreDecoded(t *testing.T) {
	for _, tt := range []struct{ encoded, decoded string }{
		{`/data\040blue`, "/data blue"},
		{`/data\011blue`, "/data\tblue"},
		{`/data\012blue`, "/data\nblue"},
		{`/data\134blue`, `/data\blue`},
		{"/data\x1b[31m", "/data\x1b[31m"},
	} {
		t.Run(tt.encoded, func(t *testing.T) {
			table := fmt.Sprintf("1 0 8:1 / %s ro - overlay overlay ro\n2 1 8:2 / %s rw - ext4 /dev/upper rw\n", tt.encoded, tt.encoded)
			got := mountFindingsFrom(strings.NewReader(table), tt.decoded+"/logs")
			requireMountInspection(t, got, "partial", "first path "+tt.decoded, "mount selection is ambiguous")
		})
	}
}

func TestMountFindingsStackWarningIsBoundedAndDeterministic(t *testing.T) {
	var records []string
	for i, path := range []string{"/data/db", "/data", "/"} {
		for j := 0; j < 100; j++ {
			records = append(records, fmt.Sprintf("%d 0 8:1 / %s ro - overlay overlay ro\n", i*100+j+1, path))
		}
	}
	got := mountFindingsFrom(strings.NewReader(strings.Join(records, "")), "/data/db/logs")
	for i, j := 0, len(records)-1; i < j; i, j = i+1, j-1 {
		records[i], records[j] = records[j], records[i]
	}
	reversed := mountFindingsFrom(strings.NewReader(strings.Join(records, "")), "/data/db/logs")
	requireMountInspection(t, got, "partial", "stacked mounts at 3 matching mount path(s), first path /;", "mount selection is ambiguous")
	if !reflect.DeepEqual(got, reversed) || len(got[0].Message) > 600 {
		t.Fatalf("warning must be bounded and deterministic: got %#v reversed %#v", got, reversed)
	}
}

func TestMountFindingsStackAndReadParseFailuresAggregate(t *testing.T) {
	prefix := "1 0 8:1 / /data ro - overlay overlay ro\n2 1 8:2 / /data rw - ext4 /dev/upper rw\nbad record\n"
	reader := io.MultiReader(strings.NewReader(prefix), mountInfoErrorReader{errors.New("input/output error")})
	got := mountFindingsFrom(reader, "/data/db")
	requireMountInspection(t, got, "partial", "1 malformed mountinfo record(s), first at line 3", "read mountinfo: input/output error", "stacked mounts at 1 matching mount path(s)", "mount selection is ambiguous")
}
