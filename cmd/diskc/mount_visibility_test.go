package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/debugc-clis/diskc/internal/disk"
	"github.com/debugc-clis/diskc/internal/health"
	"github.com/debugc-clis/diskc/internal/proc"
	"github.com/debugc-clis/diskc/internal/report"
	"github.com/debugc-clis/diskc/internal/textfmt"
)

func TestRefreshMountInspectionFailureKeepsScanEvidence(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "observed.log")
	if err := os.WriteFile(file, []byte("incident evidence"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldAttribute, oldDeleted := attributeWriters, inspectDeletedFiles
	t.Cleanup(func() { attributeWriters, inspectDeletedFiles = oldAttribute, oldDeleted })
	attributeWriters = func([]disk.File) []string { return nil }
	inspectDeletedFiles = func() ([]proc.DeletedFile, []string) { return nil, nil }
	for _, mode := range []runMode{standardMode, lightMode} {
		for _, scenario := range []struct{ name, state, reason string }{
			{"unavailable", "unavailable", "read failed"},
			{"partial", "partial", "read failed"},
			{"stacked mounts", "partial", "stacked mounts at matching paths; mount selection is ambiguous"},
		} {
			t.Run(string(mode)+"/"+scenario.name, func(t *testing.T) {
				finding := health.Finding{
					Severity: "warning", Kind: "mount-inspection",
					Message: "Mount diagnostics " + scenario.state + " for " + root + ": /proc/self/mountinfo: " + scenario.reason + "\n\x1b[31m; verify mountinfo access and the affected service's mount namespace",
				}
				calls := 0
				inspect := func(path string, _ uint64, _ health.Snapshot, _ float64) []health.Finding {
					calls++
					if path != root {
						t.Fatalf("inspection root = %q, want %q", path, root)
					}
					return []health.Finding{finding}
				}
				config := defaultScanConfig(mode)
				config.sample = 0
				var stdout, stderr bytes.Buffer
				if err := refreshWithFilesystemFindings(&stdout, &stderr, []string{root}, config, inspect); err != nil || stderr.Len() != 0 {
					t.Fatalf("text refresh: err=%v stderr=%q", err, stderr.String())
				}
				for _, want := range []string{"Disk pressure:", "Largest files", file, "System diagnostics", "[warning] " + textfmt.Safe(finding.Message)} {
					if !strings.Contains(stdout.String(), want) {
						t.Fatalf("text missing %q: %s", want, stdout.String())
					}
				}
				if strings.Contains(stdout.String(), "\x1b") || strings.Contains(stdout.String(), "is mounted read-only") {
					t.Fatalf("unsafe or unsupported mount diagnosis: %q", stdout.String())
				}
				stdout.Reset()
				config.jsonOutput = true
				if err := refreshWithFilesystemFindings(&stdout, &stderr, []string{root}, config, inspect); err != nil || stderr.Len() != 0 {
					t.Fatalf("JSON refresh: err=%v stderr=%q", err, stderr.String())
				}
				var result report.Data
				if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
					t.Fatal(err)
				}
				if result.Mode != reportMode(mode) || result.Filesystem.TotalBytes == 0 || result.ScanScope == nil || result.ScanScope.RegularFiles != 1 || len(result.Files) != 1 || result.Files[0].Path != file {
					t.Fatalf("scan/capacity evidence lost: %+v", result)
				}
				matches := 0
				for _, got := range result.Findings {
					if got.Kind == "mount-inspection" {
						matches++
						if got != finding {
							t.Fatalf("raw finding changed: %+v", got)
						}
					}
					if got.Kind == "read-only-mount" || got.Kind == "container-overlay" || got.Kind == "copy-on-write" {
						t.Fatalf("unsupported mount finding: %+v", got)
					}
				}
				if calls != 2 || matches != 1 {
					t.Fatalf("calls=%d mount inspection findings=%d", calls, matches)
				}
			})
		}
	}
}
