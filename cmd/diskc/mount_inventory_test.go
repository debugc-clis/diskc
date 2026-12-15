package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/debugc-clis/diskc/internal/disk"
	"github.com/debugc-clis/diskc/internal/proc"
	"github.com/debugc-clis/diskc/internal/textfmt"
)

func TestAllMountInventoryFailureStopsBeforeInspection(t *testing.T) {
	oldDiscover, oldAttribute, oldDeleted := discoverMounts, attributeWriters, inspectDeletedFiles
	t.Cleanup(func() {
		discoverMounts, attributeWriters, inspectDeletedFiles = oldDiscover, oldAttribute, oldDeleted
	})
	reason := "read /proc/self/mountinfo: ambiguous stacked mounts at /data\n\x1b[31m; verify mount topology in the affected service's mount namespace"
	calls := 0
	discoverMounts = func() ([]string, error) {
		calls++
		// Even if discovery has partial candidates, an error must stop all scans.
		return []string{"/unverified-mount"}, errors.New(reason)
	}
	attributeWriters = func([]disk.File) []string {
		t.Fatal("writer inspection after mount inventory failure")
		return nil
	}
	inspectDeletedFiles = func() ([]proc.DeletedFile, []string) {
		t.Fatal("deleted-open inspection after mount inventory failure")
		return nil, nil
	}
	for _, mode := range []string{"normal", "light"} {
		for _, jsonOutput := range []bool{false, true} {
			name := mode + "/text"
			if jsonOutput {
				name = mode + "/json"
			}
			t.Run(name, func(t *testing.T) {
				args := []string{"--all", "--sample", "0", t.TempDir()}
				if mode == "light" {
					args = append([]string{"light"}, args...)
				}
				if jsonOutput {
					args = append(args, "--json")
				}
				var stdout, stderr bytes.Buffer
				before := calls
				if code := run(args, &stdout, &stderr); code != 1 {
					t.Fatalf("exit=%d, want runtime error; stderr=%q", code, stderr.String())
				}
				if calls != before+1 || stdout.Len() != 0 {
					t.Fatalf("discovery calls=%d; report emitted after failure: %q", calls-before, stdout.String())
				}
				if want := "diskc: " + textfmt.Safe(reason) + "\n"; stderr.String() != want {
					t.Fatalf("stderr=%q, want %q", stderr.String(), want)
				}
				if strings.Contains(stderr.String(), "\x1b") {
					t.Fatalf("terminal control in diagnostic: %q", stderr.String())
				}
			})
		}
	}
}
