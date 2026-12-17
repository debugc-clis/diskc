package doctor

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/debugc-clis/diskc/internal/disk"
	"github.com/debugc-clis/diskc/internal/mount"
)

func TestInventoryFailureSkipsUsageAndPartialMounts(t *testing.T) {
	oldList, oldUsage := listMounts, filesystemUsage
	t.Cleanup(func() { listMounts, filesystemUsage = oldList, oldUsage })
	for _, partial := range []bool{false, true} {
		name := "unavailable"
		if partial {
			name = "partial"
		}
		t.Run(name, func(t *testing.T) {
			listMounts = func() ([]mount.Info, error) {
				if partial {
					return []mount.Info{{Path: "/", Kind: mount.KindLocal, ReadOnly: true}}, errors.New("mount inventory read failed")
				}
				return nil, errors.New("mount inventory open failed")
			}
			filesystemUsage = func(string) (disk.Filesystem, error) {
				t.Fatal("usage must not probe a possibly stale mount after inventory failure")
				return disk.Filesystem{}, nil
			}
			report := Collect("/possibly-stale/archive")
			assertUnmeasuredInventoryFailure(t, report)
			if report.Defaults.Top != 20 || report.Version == "" {
				t.Fatalf("independent configuration/build checks lost: %+v", report)
			}
		})
	}
}

func TestRunInventoryFailureTextAndJSON(t *testing.T) {
	oldList, oldUsage := listMounts, filesystemUsage
	t.Cleanup(func() { listMounts, filesystemUsage = oldList, oldUsage })
	reason := "cannot read /proc/self/mountinfo: permission denied\n\x1b[31m"
	listMounts = func() ([]mount.Info, error) { return nil, errors.New(reason) }
	filesystemUsage = func(string) (disk.Filesystem, error) {
		t.Fatal("usage called after inventory failure")
		return disk.Filesystem{}, nil
	}
	for _, mode := range []string{"text", "json"} {
		t.Run(mode, func(t *testing.T) {
			args := []string{"/possibly-stale/archive"}
			if mode == "json" {
				args = append(args, "--json")
			}
			var output bytes.Buffer
			if err := Run(args, &output); err != nil {
				t.Fatalf("inventory failures should remain report findings: %v", err)
			}
			if mode == "json" {
				var report Report
				if err := json.Unmarshal(output.Bytes(), &report); err != nil {
					t.Fatal(err)
				}
				assertUnmeasuredInventoryFailure(t, report)
				var inventoryDetail string
				for _, check := range report.Checks {
					if check.Name == "mount inventory" {
						inventoryDetail = check.Detail
					}
				}
				if inventoryDetail != reason {
					t.Fatalf("JSON lost raw failure reason: %q", inventoryDetail)
				}
				var fields map[string]json.RawMessage
				if err := json.Unmarshal(output.Bytes(), &fields); err != nil {
					t.Fatal(err)
				}
				for _, key := range []string{"mount", "filesystem"} {
					if _, found := fields[key]; found {
						t.Fatalf("unmeasured %s must be omitted: %s", key, output.String())
					}
				}
			} else {
				text := output.String()
				for _, want := range []string{"[WARNING] mount inventory", "[WARNING] filesystem access", "capacity and inode usage are unmeasured", "mount namespace", "responsiveness", "Configuration (built-in defaults", "process inspection", `permission denied\n\x1b[31m`, "issue(s) found"} {
					if !strings.Contains(text, want) {
						t.Errorf("text missing %q: %s", want, text)
					}
				}
				if strings.Contains(text, "\x1b") || strings.Contains(text, "may be incomplete") || strings.Contains(text, "[OK] capacity") || strings.Contains(text, "[OK] inodes") || strings.Contains(text, "No problems found") {
					t.Fatalf("unsafe or misleading failure output: %s", text)
				}
			}
		})
	}
}

func TestInventorySuccessStillProbesLocalUsage(t *testing.T) {
	oldList, oldUsage := listMounts, filesystemUsage
	t.Cleanup(func() { listMounts, filesystemUsage = oldList, oldUsage })
	listMounts = func() ([]mount.Info, error) {
		return []mount.Info{{Path: "/", Kind: mount.KindLocal}}, nil
	}
	calls := 0
	filesystemUsage = func(path string) (disk.Filesystem, error) {
		calls++
		if path != "/data" {
			t.Fatalf("wrong usage path: %q", path)
		}
		return disk.Filesystem{PressurePercent: 92, InodePercent: 96, AvailableBytes: 1024}, nil
	}
	report := Collect("/data")
	if calls != 1 || report.Mount == nil || report.Filesystem == nil {
		t.Fatalf("local usage missing: calls=%d report=%+v", calls, report)
	}
	found := map[string]string{}
	for _, check := range report.Checks {
		found[check.Name] = check.Status
	}
	if found["capacity"] != "WARNING" || found["inodes"] != "CRITICAL" {
		t.Fatalf("local pressure findings changed: %+v", report.Checks)
	}
}

func assertUnmeasuredInventoryFailure(t *testing.T, report Report) {
	t.Helper()
	if report.Mount != nil || report.Filesystem != nil {
		t.Fatalf("inventory failure must not expose selected mount or usage: %+v", report)
	}
	found := map[string]Check{}
	for _, check := range report.Checks {
		found[check.Name] = check
		if check.Name == "capacity" || check.Name == "inodes" || check.Name == "read-only mount" || check.Name == "remote mount" {
			t.Fatalf("unconfirmed mount/usage finding: %+v", check)
		}
	}
	for _, name := range []string{"mount inventory", "filesystem access"} {
		if found[name].Status != "WARNING" || found[name].Advice == "" {
			t.Fatalf("missing actionable %s warning: %+v", name, report.Checks)
		}
	}
	if !strings.Contains(found["filesystem access"].Detail, "unmeasured") || found["process inspection"].Status == "" {
		t.Fatalf("missing visibility or independent process check: %+v", report.Checks)
	}
}
