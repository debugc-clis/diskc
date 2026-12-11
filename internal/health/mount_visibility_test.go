package health

import (
	"bufio"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func requireMountInspection(t *testing.T, findings []Finding, fragments ...string) {
	t.Helper()
	if len(findings) != 1 || findings[0].Severity != "warning" || findings[0].Kind != "mount-inspection" {
		t.Fatalf("expected only mount visibility finding, got %#v", findings)
	}
	for _, fragment := range append(fragments, mountInfoPath, "state is unconfirmed", "Verify mountinfo access", "affected service's mount namespace") {
		if !strings.Contains(findings[0].Message, fragment) {
			t.Errorf("message %q missing %q", findings[0].Message, fragment)
		}
	}
}

func TestMountFindingsForOSOpenFailuresAndSkip(t *testing.T) {
	root := "/data\nraw\x1b[31m"
	for _, openErr := range []error{os.ErrPermission, os.ErrNotExist, errors.New("input/output error\nraw\x1b[31m")} {
		calls := 0
		findings := mountFindingsForOS(root, "linux", func(path string) (io.ReadCloser, error) {
			calls++
			if path != mountInfoPath {
				t.Fatalf("unexpected open path %q", path)
			}
			return nil, openErr
		})
		requireMountInspection(t, findings, "unavailable", root, openErr.Error())
		if calls != 1 {
			t.Fatalf("open calls = %d", calls)
		}
	}
	for _, goos := range []string{"darwin", "freebsd", "windows"} {
		if got := mountFindingsForOS(root, goos, func(string) (io.ReadCloser, error) {
			t.Fatal("non-Linux must not inspect mountinfo")
			return nil, nil
		}); got != nil {
			t.Fatalf("%s findings = %#v", goos, got)
		}
	}
}

type mountInfoReadCloser struct {
	io.Reader
	closed bool
}

func (r *mountInfoReadCloser) Close() error { r.closed = true; return nil }

func TestMountFindingsForOSCompleteReadAndClose(t *testing.T) {
	reader := &mountInfoReadCloser{Reader: strings.NewReader("1 0 8:1 / / rw - ext4 /dev/sda1 rw\n")}
	got := mountFindingsForOS("/data", "linux", func(string) (io.ReadCloser, error) { return reader, nil })
	if len(got) != 0 || !reader.closed {
		t.Fatalf("healthy completed table = %#v; closed = %v", got, reader.closed)
	}
}

type mountInfoErrorReader struct{ err error }

func (r mountInfoErrorReader) Read([]byte) (int, error) { return 0, r.err }

func TestMountFindingsReadFailuresSuppressUnconfirmedPrefix(t *testing.T) {
	readErr := errors.New("input/output error\nraw\x1b[31m")
	for _, tt := range []struct {
		name, prefix, visibility string
	}{
		{"no records", "", "unavailable"},
		{"unrelated record", "1 0 8:1 / /other rw - ext4 /dev/sda1 rw\n", "partial"},
		{"read-only overlay parent", "1 0 0:1 / / ro - overlay overlay ro\n", "partial"},
		{"copy-on-write parent", "1 0 0:1 / / rw - btrfs /dev/sda1 rw\n", "partial"},
		{"observed deepest is still unconfirmed", "1 0 0:1 / / ro - ext4 /dev/sda1 ro\n2 1 0:2 / /data ro - zfs pool ro\n", "partial"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			reader := io.MultiReader(strings.NewReader(tt.prefix), mountInfoErrorReader{readErr})
			findings := mountFindingsFrom(reader, "/data/db")
			requireMountInspection(t, findings, tt.visibility, "/data/db", readErr.Error())
		})
	}
}

func TestMountFindingsScannerLimitIsVisible(t *testing.T) {
	for _, prefix := range []string{"", "1 0 0:1 / / ro - overlay overlay ro\n"} {
		visibility := "unavailable"
		if prefix != "" {
			visibility = "partial"
		}
		findings := mountFindingsFrom(strings.NewReader(prefix+strings.Repeat("x", bufio.MaxScanTokenSize)), "/data")
		requireMountInspection(t, findings, visibility, "token too long")
	}
}

func TestMountFindingsMalformedAndMissingTables(t *testing.T) {
	for _, tt := range []struct {
		name, table, visibility, reason string
	}{
		{"empty", "", "unavailable", "no matching mountinfo entry"},
		{"no matching entry", "1 0 8:1 / /database rw - ext4 /dev/sda1 rw\n", "unavailable", "no matching mountinfo entry"},
		{"missing separator", "not a mountinfo record\n", "unavailable", "1 malformed mountinfo record(s), first at line 1"},
		{"missing required prefix field", "1 0 8:1 / /data - ext4\n", "unavailable", "1 malformed mountinfo record(s), first at line 1"},
		{"missing type", "1 0 8:1 / /data rw - \n", "unavailable", "1 malformed mountinfo record(s), first at line 1"},
		{"relative mount path", "1 0 8:1 / data rw - ext4 /dev/sda1 rw\n", "unavailable", "1 malformed mountinfo record(s), first at line 1"},
		{"parent followed by malformed child", "1 0 0:1 / / ro - overlay overlay ro\nmalformed\n", "partial", "1 malformed mountinfo record(s), first at line 2"},
		{"malformed before valid", "malformed\n1 0 8:1 / /data rw - ext4 /dev/sda1 rw\n", "partial", "1 malformed mountinfo record(s), first at line 1"},
		{"aggregate failures", "malformed\n\n1 0 8:1 / /data rw - ext4 /dev/sda1 rw\nbad again\n", "partial", "3 malformed mountinfo record(s), first at line 1"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			findings := mountFindingsFrom(strings.NewReader(tt.table), "/data/db")
			requireMountInspection(t, findings, tt.visibility, tt.reason)
			if strings.Contains(findings[0].Message, "bad again") {
				t.Fatal("warning must not echo malformed table contents")
			}
		})
	}
}

func TestMountFindingsReadAndParseFailuresAggregate(t *testing.T) {
	reader := io.MultiReader(strings.NewReader("1 0 8:1 / / ro - ext4 /dev/sda1 ro\nbad\n"), mountInfoErrorReader{errors.New("read failed")})
	findings := mountFindingsFrom(reader, "/data")
	requireMountInspection(t, findings, "partial", "1 malformed mountinfo record(s), first at line 2", "read mountinfo: read failed")
}

func TestMountFindingsRootResolutionFailure(t *testing.T) {
	// A child process can remove its own working directory without changing
	// the parent test process's working directory or other tests' behavior.
	if os.Getenv("DISKC_TEST_MOUNT_MISSING_CWD") == "1" {
		dir, err := os.MkdirTemp("", "diskc-mount-cwd-")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chdir(dir); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(dir); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Getwd(); err == nil {
			t.Skip("platform retains the removed working directory path")
		}
		findings := mountFindingsFrom(strings.NewReader(""), "relative-root")
		requireMountInspection(t, findings, "unavailable", "relative-root", "resolve root:")
		return
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(binary, "-test.run=^TestMountFindingsRootResolutionFailure$")
	command.Env = append(os.Environ(), "DISKC_TEST_MOUNT_MISSING_CWD=1")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("missing-CWD subprocess: %v\n%s", err, output)
	}
}

func TestMountFindingsRelativeRootStillMatches(t *testing.T) {
	got := mountFindingsFrom(strings.NewReader("1 0 8:1 / / rw - ext4 /dev/sda1 rw\n"), "data")
	if len(got) != 0 {
		t.Fatalf("complete healthy table = %#v", got)
	}
}
