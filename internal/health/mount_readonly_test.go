package health

import (
	"reflect"
	"strings"
	"testing"
)

func TestMountFindingsReadOnlyFlags(t *testing.T) {
	readOnly := Finding{Severity: "critical", Kind: "read-only-mount", Message: "/data is mounted read-only (ext4)"}
	for _, tt := range []struct {
		name         string
		mountOptions string
		post         string
		want         []Finding
	}{
		{"superblock read-only", "rw,relatime", "ext4 /dev/sda1 ro,errors=remount-ro", []Finding{readOnly}},
		{"mount read-only", "ro,relatime", "ext4 /dev/sda1 rw", []Finding{readOnly}},
		{"both read-only", "ro,relatime", "ext4 /dev/sda1 ro", []Finding{readOnly}},
		{"read-write", "rw,relatime", "ext4 /dev/sda1 rw", []Finding{}},
		{"remount policy is not current state", "rw,errors=remount-ro", "ext4 /dev/sda1 rw,errors=remount-ro", []Finding{}},
		{"ro is exact option", "rw,rootcontext=ro", "ext4 /dev/sda1 rw,ro=1", []Finding{}},
		{"optional fields precede separator", "rw,relatime shared:1 master:2", "ext4 /dev/sda1 ro", []Finding{readOnly}},
		{"missing superblock options", "rw", "ext4 /dev/sda1", []Finding{}},
		{"missing superblock options keeps mount flag", "ro", "ext4 /dev/sda1", []Finding{readOnly}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			mountinfo := "36 25 8:1 / /data " + tt.mountOptions + " - " + tt.post + "\n"
			got := mountFindingsFrom(strings.NewReader(mountinfo), "/data/db")
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("findings = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestMountFindingsReadOnlyUsesSelectedMount(t *testing.T) {
	for _, tt := range []struct {
		name      string
		mountinfo string
		root      string
		want      []Finding
	}{
		{
			name: "writable child replaces read-only parent",
			mountinfo: "1 0 8:1 / / rw - ext4 /dev/sda1 ro\n" +
				"2 1 8:2 / /data rw - xfs /dev/sda2 rw\n",
			root: "/data/db",
			want: []Finding{},
		},
		{
			name: "later read-only parent cannot replace writable child",
			mountinfo: "2 1 8:2 / /data rw - xfs /dev/sda2 rw\n" +
				"1 0 8:1 / / rw - ext4 /dev/sda1 ro\n",
			root: "/data/db",
			want: []Finding{},
		},
		{
			name: "read-only child replaces writable parent",
			mountinfo: "1 0 8:1 / / rw - ext4 /dev/sda1 rw\n" +
				"2 1 8:2 / /data rw - xfs /dev/sda2 ro\n",
			root: "/data/db",
			want: []Finding{{Severity: "critical", Kind: "read-only-mount", Message: "/data is mounted read-only (xfs)"}},
		},
		{
			name: "unrelated prefix does not match",
			mountinfo: "1 0 8:1 / / rw - ext4 /dev/sda1 rw\n" +
				"2 1 8:2 / /database rw - xfs /dev/sda2 ro\n",
			root: "/data/db",
			want: []Finding{},
		},
		{
			name: "escaped mount path and overlay finding",
			mountinfo: "1 0 8:1 / / rw - ext4 /dev/sda1 rw\n" +
				"2 1 0:2 / /data\\040blue rw - overlay overlay ro\n",
			root: "/data blue/db",
			want: []Finding{
				{Severity: "critical", Kind: "read-only-mount", Message: "/data blue is mounted read-only (overlay)"},
				{Severity: "info", Kind: "container-overlay", Message: "/data blue is an overlay filesystem; inspect container writable layers and volumes"},
			},
		},
		{
			name:      "copy-on-write finding remains",
			mountinfo: "2 1 8:2 / /data rw - btrfs /dev/sda2 ro\n",
			root:      "/data",
			want: []Finding{
				{Severity: "critical", Kind: "read-only-mount", Message: "/data is mounted read-only (btrfs)"},
				{Severity: "info", Kind: "copy-on-write", Message: "/data uses btrfs; snapshots or copy-on-write metadata can consume space beyond ordinary file totals"},
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := mountFindingsFrom(strings.NewReader(tt.mountinfo), tt.root)
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("findings = %#v, want %#v", got, tt.want)
			}
		})
	}
}
