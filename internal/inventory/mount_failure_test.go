package inventory

import (
	"bytes"
	"errors"
	"testing"

	"github.com/debugc-clis/diskc/internal/disk"
	"github.com/debugc-clis/diskc/internal/mount"
)

func TestMountInventoryFailureDoesNotProbeOrEmitPartialList(t *testing.T) {
	oldList, oldUsage := listMounts, filesystemUsage
	t.Cleanup(func() { listMounts, filesystemUsage = oldList, oldUsage })
	wantErr := errors.New("ambiguous stacked mounts at /data\n\x1b[31m; verify mount topology")
	listMounts = func() ([]mount.Info, error) {
		return []mount.Info{{Path: "/data", Kind: mount.KindLocal}}, wantErr
	}
	filesystemUsage = func(path string) (disk.Filesystem, error) {
		t.Fatalf("capacity probed at unverified mount %q", path)
		return disk.Filesystem{}, nil
	}
	for _, args := range [][]string{nil, {"--json"}} {
		var stdout, stderr bytes.Buffer
		if err := Run(args, &stdout, &stderr); !errors.Is(err, wantErr) {
			t.Fatalf("error=%v, want original inventory error", err)
		}
		if stdout.Len() != 0 || stderr.Len() != 0 {
			t.Fatalf("partial inventory emitted: stdout=%q stderr=%q", stdout.String(), stderr.String())
		}
	}
}
