package shares

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mordilloSan/LinuxIO/backend/bridge/apischema"
	"github.com/mordilloSan/LinuxIO/backend/bridge/internal/bridgeipc"
)

// fakeSELinux points selinuxRoot at a folder of the test's: enforce holds
// mode ("" for no selinuxfs at all) and each boolean its value ("" for a
// policy without it). setsebool is recorded and, when it succeeds, turns the
// boolean on in that folder as the kernel would.
type fakeSELinux struct {
	root  string
	calls [][]string
	fail  error
}

func setupSELinux(t *testing.T, mode string, booleans map[string]string) *fakeSELinux {
	t.Helper()
	f := &fakeSELinux{root: t.TempDir()}
	origRoot, origRun := selinuxRoot, setsebool
	t.Cleanup(func() { selinuxRoot, setsebool = origRoot, origRun })
	selinuxRoot = f.root
	if mode != "" {
		writeSELinux(t, filepath.Join(f.root, "enforce"), mode)
		for name, value := range booleans {
			if value != "" {
				writeSELinux(t, filepath.Join(f.root, "booleans", name), value)
			}
		}
	}
	setsebool = func(_ context.Context, args ...string) ([]byte, error) {
		f.calls = append(f.calls, args)
		if f.fail != nil {
			return []byte("Could not change active booleans: Permission denied\n"), f.fail
		}
		writeSELinux(t, filepath.Join(f.root, "booleans", args[1]), "1 1")
		return nil, nil
	}
	return f
}

func writeSELinux(t *testing.T, path, value string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(value), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A service is blocked only while SELinux is enforcing with its boolean off.
func TestSELinuxStatus(t *testing.T) {
	tests := []struct {
		name     string
		mode     string
		booleans map[string]string
		want     apischema.SELinuxStatus
	}{
		{"no SELinux", "", nil, apischema.SELinuxStatus{}},
		{"permissive", "0", map[string]string{"samba_export_all_rw": "0 0", "rsync_export_all_ro": "0 0"}, apischema.SELinuxStatus{}},
		{"enforcing, both off", "1\n", map[string]string{"samba_export_all_rw": "0 0", "rsync_export_all_ro": "0 0"},
			apischema.SELinuxStatus{SambaBlocked: true, RsyncBlocked: true}},
		{"enforcing, Samba's on", "1", map[string]string{"samba_export_all_rw": "1 1", "rsync_export_all_ro": "0 0"},
			apischema.SELinuxStatus{RsyncBlocked: true}},
		// The value in force counts, not one pending a commit.
		{"enforcing, rsync's on and pending off", "1", map[string]string{"samba_export_all_rw": "0 0", "rsync_export_all_ro": "1 0"},
			apischema.SELinuxStatus{SambaBlocked: true}},
		{"a policy without the booleans", "1", nil, apischema.SELinuxStatus{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupSELinux(t, tt.mode, tt.booleans)
			got, err := selinuxStatus()
			if err != nil || got != tt.want {
				t.Errorf("selinuxStatus() = %+v, %v, want %+v", got, err, tt.want)
			}
		})
	}
}

// sebooleansOff is what Fedora ships: both booleans off.
var sebooleansOff = map[string]string{"samba_export_all_rw": "0 0", "rsync_export_all_ro": "0 0"}

func TestAllowSELinuxTurnsOnTheServicesBoolean(t *testing.T) {
	f := setupSELinux(t, "1", sebooleansOff)
	ctx := context.Background()
	got, err := AllowSELinux(ctx, apischema.SELinuxAllowRequest{Service: "samba"})
	if err != nil || got != (apischema.SELinuxStatus{RsyncBlocked: true}) {
		t.Fatalf("allow samba = %+v, %v", got, err)
	}
	got, err = AllowSELinux(ctx, apischema.SELinuxAllowRequest{Service: "rsync"})
	if err != nil || got != (apischema.SELinuxStatus{}) {
		t.Fatalf("allow rsync = %+v, %v", got, err)
	}
	// -P: persistently.
	want := [][]string{{"-P", "samba_export_all_rw", "on"}, {"-P", "rsync_export_all_ro", "on"}}
	if !slices.EqualFunc(f.calls, want, slices.Equal) {
		t.Errorf("setsebool calls = %v, want %v", f.calls, want)
	}
}

// Only the two services of the table: never a boolean's name.
func TestAllowSELinuxRefusesAnotherService(t *testing.T) {
	f := setupSELinux(t, "1", sebooleansOff)
	for _, service := range []string{"", "nfs", "samba_export_all_rw", "Samba"} {
		if _, err := AllowSELinux(context.Background(), apischema.SELinuxAllowRequest{Service: service}); !errors.Is(err, bridgeipc.ErrInvalidArgs) {
			t.Errorf("allow %q = %v, want ErrInvalidArgs", service, err)
		}
	}
	if len(f.calls) != 0 {
		t.Errorf("setsebool ran: %v", f.calls)
	}
}

func TestAllowSELinuxChangesNothingUnblocked(t *testing.T) {
	for _, tt := range []struct {
		name     string
		mode     string
		booleans map[string]string
	}{
		{"already on", "1", map[string]string{"samba_export_all_rw": "1 1"}},
		{"permissive", "0", sebooleansOff},
		{"no SELinux", "", nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := setupSELinux(t, tt.mode, tt.booleans)
			if _, err := AllowSELinux(context.Background(), apischema.SELinuxAllowRequest{Service: "samba"}); err != nil || len(f.calls) != 0 {
				t.Errorf("err = %v, setsebool calls = %v, want none", err, f.calls)
			}
		})
	}
}

func TestAllowSELinuxFailureSaysWhatSetseboolPrinted(t *testing.T) {
	f := setupSELinux(t, "1", sebooleansOff)
	f.fail = errors.New("exit status 1")
	_, err := AllowSELinux(context.Background(), apischema.SELinuxAllowRequest{Service: "samba"})
	if err == nil || !strings.Contains(err.Error(), "Could not change active booleans") || !strings.Contains(err.Error(), "setsebool -P samba_export_all_rw on") {
		t.Errorf("AllowSELinux() = %v, want setsebool's command and output", err)
	}
}
