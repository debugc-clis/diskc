package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/debugc-clis/diskc/internal/disk"
	"github.com/debugc-clis/diskc/internal/health"
	"github.com/debugc-clis/diskc/internal/proc"
	"github.com/debugc-clis/diskc/internal/report"
	"github.com/debugc-clis/diskc/internal/textfmt"
)

func TestRefreshSymlinkRootUsesScannedMount(t *testing.T) {
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(parent, "target data\n\x1b[31m")
	if err := os.MkdirAll(filepath.Join(target, "child"), 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(target, "child", "app.log")
	if err := os.WriteFile(file, []byte("observed file"), 0o600); err != nil {
		t.Fatal(err)
	}
	directoryAlias := filepath.Join(parent, "directory alias\t")
	fileAlias := filepath.Join(parent, "file alias")
	for alias, destination := range map[string]string{directoryAlias: target, fileAlias: file} {
		if err := os.Symlink(destination, alias); err != nil {
			t.Fatal(err)
		}
	}

	// Keep standard-mode process work separate from mount routing. Light mode
	// already disables it; all other scan and report behavior remains real.
	oldAttribute, oldDeleted := attributeWriters, inspectDeletedFiles
	t.Cleanup(func() { attributeWriters, inspectDeletedFiles = oldAttribute, oldDeleted })
	attributeWriters = func([]disk.File) []string { return nil }
	inspectDeletedFiles = func() ([]proc.DeletedFile, []string) { return nil, nil }

	for _, root := range []struct{ name, requested, resolved string }{
		{"directory", directoryAlias, target},
		{"file", fileAlias, file},
		{"ancestor", filepath.Join(directoryAlias, "child"), filepath.Join(target, "child")},
	} {
		filesystem, err := disk.FilesystemUsage(root.requested)
		if err != nil {
			t.Fatal(err)
		}
		for _, mode := range []runMode{standardMode, lightMode} {
			for _, targetReadOnly := range []bool{true, false} {
				for _, jsonOutput := range []bool{false, true} {
					name := fmt.Sprintf("%s/%s/target-read-only=%t/json=%t", root.name, mode, targetReadOnly, jsonOutput)
					t.Run(name, func(t *testing.T) {
						config := defaultScanConfig(mode)
						config.sample, config.jsonOutput = 0, jsonOutput
						targetFinding := health.Finding{Severity: "info", Kind: "container-overlay", Message: root.resolved + " is an overlay filesystem"}
						sourceFinding := health.Finding{Severity: "critical", Kind: "read-only-mount", Message: root.requested + " source mount is read-only"}
						if targetReadOnly {
							targetFinding = health.Finding{Severity: "critical", Kind: "read-only-mount", Message: root.resolved + " target mount is read-only"}
							sourceFinding = health.Finding{Severity: "info", Kind: "copy-on-write", Message: root.requested + " source mount uses btrfs"}
						}
						calls := 0
						findings := func(path string, device uint64, before health.Snapshot, seconds float64) []health.Finding {
							calls++
							if device != filesystem.Device || before.Found || seconds != 0 {
								t.Fatalf("unexpected health observation: device=%d before=%+v seconds=%v", device, before, seconds)
							}
							if path == root.resolved {
								return []health.Finding{targetFinding}
							}
							return []health.Finding{sourceFinding}
						}
						var stdout, stderr bytes.Buffer
						if err := refreshWithFilesystemFindings(&stdout, &stderr, []string{root.requested}, config, findings); err != nil || stderr.Len() != 0 {
							t.Fatalf("refresh failed: %v, stderr=%q", err, stderr.String())
						}
						if calls != 1 {
							t.Fatalf("filesystem health called %d times, want once", calls)
						}
						if !jsonOutput {
							for _, want := range []string{textfmt.Safe(root.requested), "Scan scope: " + textfmt.Safe(root.resolved), "[" + targetFinding.Severity + "] " + textfmt.Safe(targetFinding.Message), textfmt.Safe(file)} {
								if !strings.Contains(stdout.String(), want) {
									t.Fatalf("text missing %q: %s", want, stdout.String())
								}
							}
							if strings.Contains(stdout.String(), textfmt.Safe(sourceFinding.Message)) || strings.Contains(stdout.String(), "\x1b") {
								t.Fatalf("text contains source-mount diagnosis or raw terminal control: %q", stdout.String())
							}
							return
						}
						var result report.Data
						if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
							t.Fatalf("invalid JSON: %v\n%s", err, stdout.String())
						}
						if result.Filesystem.Path != root.requested || result.ScanScope == nil || result.ScanScope.Root != root.resolved {
							t.Fatalf("requested summary or resolved scope changed: %+v", result)
						}
						if len(result.Files) != 1 || result.Files[0].Path != file {
							t.Fatalf("canonical scanned file lost: %+v", result.Files)
						}
						var mountFindings []health.Finding
						for _, finding := range result.Findings {
							switch finding.Kind {
							case "read-only-mount", "copy-on-write", "container-overlay":
								mountFindings = append(mountFindings, finding)
							}
						}
						if !reflect.DeepEqual(mountFindings, []health.Finding{targetFinding}) {
							t.Fatalf("mount findings = %+v, want target %+v", mountFindings, targetFinding)
						}
						if result.Mode != reportMode(mode) {
							t.Fatalf("mode = %q, want %q", result.Mode, reportMode(mode))
						}
					})
				}
			}
		}
	}
}
