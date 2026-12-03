package shares

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"

	"github.com/mordilloSan/LinuxIO/backend/bridge/internal/bridgeipc"
)

func TestReloadSambaUsesSmbcontrolWhenAvailable(t *testing.T) {
	origSmbcontrolReload := smbcontrolReload
	origSystemdReloadUnit := systemdReloadUnit
	t.Cleanup(func() {
		smbcontrolReload = origSmbcontrolReload
		systemdReloadUnit = origSystemdReloadUnit
	})

	smbcontrolCalls := 0
	systemdCalls := 0

	smbcontrolReload = func(context.Context) ([]byte, error) {
		smbcontrolCalls++
		return nil, nil
	}
	systemdReloadUnit = func(context.Context, string) error {
		systemdCalls++
		return nil
	}

	if err := reloadSamba(context.Background()); err != nil {
		t.Fatalf("reloadSamba() error = %v", err)
	}
	if smbcontrolCalls != 1 {
		t.Fatalf("smbcontrolReload calls = %d, want 1", smbcontrolCalls)
	}
	if systemdCalls != 0 {
		t.Fatalf("systemdReloadUnit calls = %d, want 0", systemdCalls)
	}
}

func TestReloadSambaFallsBackToSystemdUnits(t *testing.T) {
	origSmbcontrolReload := smbcontrolReload
	origSystemdReloadUnit := systemdReloadUnit
	t.Cleanup(func() {
		smbcontrolReload = origSmbcontrolReload
		systemdReloadUnit = origSystemdReloadUnit
	})

	var gotUnits []string

	smbcontrolReload = func(context.Context) ([]byte, error) {
		return []byte("smbcontrol failed"), errors.New("boom")
	}
	systemdReloadUnit = func(_ context.Context, name string) error {
		gotUnits = append(gotUnits, name)
		if name == "smb.service" {
			return nil
		}
		return errors.New("missing unit")
	}

	if err := reloadSamba(context.Background()); err != nil {
		t.Fatalf("reloadSamba() error = %v", err)
	}

	wantUnits := []string{"smbd.service", "smb.service"}
	if !reflect.DeepEqual(gotUnits, wantUnits) {
		t.Fatalf("systemd reload attempts = %v, want %v", gotUnits, wantUnits)
	}
}

func TestReloadSambaReturnsErrorWhenAllMethodsFail(t *testing.T) {
	origSmbcontrolReload := smbcontrolReload
	origSystemdReloadUnit := systemdReloadUnit
	t.Cleanup(func() {
		smbcontrolReload = origSmbcontrolReload
		systemdReloadUnit = origSystemdReloadUnit
	})

	var gotUnits []string

	smbcontrolReload = func(context.Context) ([]byte, error) {
		return []byte("smbcontrol failed"), errors.New("boom")
	}
	systemdReloadUnit = func(_ context.Context, name string) error {
		gotUnits = append(gotUnits, name)
		return errors.New("missing unit")
	}

	err := reloadSamba(context.Background())
	if err == nil {
		t.Fatal("reloadSamba() error = nil, want non-nil")
	}

	wantUnits := []string{"smbd.service", "smb.service", "samba.service"}
	if !reflect.DeepEqual(gotUnits, wantUnits) {
		t.Fatalf("systemd reload attempts = %v, want %v", gotUnits, wantUnits)
	}
}

// useTempSmbConf points smbConfFile at a fresh temporary location for the
// duration of the test and returns the file path.
func useTempSmbConf(t *testing.T) string {
	t.Helper()
	origFile, origLock := smbConfFile, confLockFile
	t.Cleanup(func() { smbConfFile, confLockFile = origFile, origLock })

	root := t.TempDir()
	dir := filepath.Join(root, "samba")
	smbConfFile, confLockFile = filepath.Join(dir, "smb.conf"), filepath.Join(root, "lock")
	return smbConfFile
}

// stubSambaAvailable overrides the create/update/delete availability gate.
func stubSambaAvailable(t *testing.T, ok bool, err error) {
	t.Helper()
	orig := sambaServerAvailable
	t.Cleanup(func() { sambaServerAvailable = orig })
	sambaServerAvailable = func() (bool, error) { return ok, err }
}

func TestCreateSambaShareUnavailableLeavesNoOrphanDir(t *testing.T) {
	useTempSmbConf(t)
	stubSambaAvailable(t, false, errors.New("smbd not found (install samba)"))

	sharePath := filepath.Join(t.TempDir(), "share")
	err := CreateSambaShare(context.Background(), "Orphan", map[string]string{"path": sharePath})
	if err == nil {
		t.Fatal("CreateSambaShare() error = nil, want unavailable error")
	}
	if !strings.Contains(err.Error(), "smbd") {
		t.Fatalf("error = %q, want it to mention the missing smbd binary", err)
	}
	if _, statErr := os.Stat(sharePath); !os.IsNotExist(statErr) {
		t.Fatalf("share directory %s should not exist after a failed create (stat err = %v)", sharePath, statErr)
	}
	if _, statErr := os.Stat(smbConfFile); !os.IsNotExist(statErr) {
		t.Fatalf("smb.conf should not have been created when Samba is unavailable")
	}
}

func TestCreateSambaShareCreatesMissingConfAndAppends(t *testing.T) {
	confFile := useTempSmbConf(t)
	stubSambaAvailable(t, true, nil)

	origReload := smbcontrolReload
	t.Cleanup(func() { smbcontrolReload = origReload })
	reloadCalls := 0
	smbcontrolReload = func(context.Context) ([]byte, error) {
		reloadCalls++
		return nil, nil
	}

	sharePath := filepath.Join(t.TempDir(), "share")
	if err := CreateSambaShare(context.Background(), "Docs", map[string]string{
		"path":    sharePath,
		"comment": "shared docs",
	}); err != nil {
		t.Fatalf("CreateSambaShare() error = %v", err)
	}

	if reloadCalls != 1 {
		t.Fatalf("reload calls = %d, want 1", reloadCalls)
	}
	if info, err := os.Stat(sharePath); err != nil || !info.IsDir() {
		t.Fatalf("share directory %s not created (err = %v)", sharePath, err)
	}

	data, err := os.ReadFile(confFile)
	if err != nil {
		t.Fatalf("reading smb.conf: %v", err)
	}
	content := string(data)
	for _, want := range []string{"[Docs]", "path = " + sharePath, "comment = shared docs"} {
		if !strings.Contains(content, want) {
			t.Fatalf("smb.conf missing %q:\n%s", want, content)
		}
	}
}

func stubSmbcontrolReload(t *testing.T) {
	t.Helper()
	orig := smbcontrolReload
	t.Cleanup(func() { smbcontrolReload = orig })
	smbcontrolReload = func(context.Context) ([]byte, error) { return nil, nil }
}

func TestCreateSambaShareDirectoryIsWorldTraversableDespiteUmask(t *testing.T) {
	useTempSmbConf(t)
	stubSambaAvailable(t, true, nil)
	stubSmbcontrolReload(t)
	oldUmask := syscall.Umask(0o077)
	t.Cleanup(func() { syscall.Umask(oldUmask) })

	root := t.TempDir()
	existing := filepath.Join(root, "existing")
	if err := os.Mkdir(existing, 0o700); err != nil {
		t.Fatal(err)
	}
	created := filepath.Join(root, "created")

	for name, path := range map[string]string{"Existing": existing, "Created": created} {
		if err := CreateSambaShare(context.Background(), name, map[string]string{"path": path}); err != nil {
			t.Fatalf("CreateSambaShare(%s) error = %v", name, err)
		}
	}

	if info, err := os.Stat(created); err != nil || info.Mode().Perm() != 0o755 {
		t.Fatalf("created dir mode = %v (err %v), want 0755", info.Mode().Perm(), err)
	}
	if info, err := os.Stat(existing); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("existing dir mode = %v (err %v), want untouched 0700", info.Mode().Perm(), err)
	}
}

func TestCreateSambaShareAppendsOnFreshLine(t *testing.T) {
	confFile := useTempSmbConf(t)
	stubSambaAvailable(t, true, nil)
	stubSmbcontrolReload(t)

	if err := os.MkdirAll(filepath.Dir(confFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(confFile, []byte("[global]\n   workgroup = X"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := CreateSambaShare(context.Background(), "Docs", map[string]string{"path": filepath.Join(t.TempDir(), "d")}); err != nil {
		t.Fatalf("CreateSambaShare() error = %v", err)
	}

	data, err := os.ReadFile(confFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "workgroup = X\n\n[Docs]\n") {
		t.Fatalf("share glued to the previous line:\n%s", data)
	}
}

// The section names the path cleaned, as the folder made for it is, so a ..
// or a trailing slash cannot make one folder and share another. The caller's
// map keeps what it was given.
func TestSambaShareWritesTheCleanedPath(t *testing.T) {
	confFile := useTempSmbConf(t)
	stubSambaAvailable(t, true, nil)
	stubSmbcontrolReload(t)
	base := t.TempDir()

	for name, path := range map[string]string{"DotDot": base + "/a/../b", "Slash": base + "/c/"} {
		props := map[string]string{"path": path}
		if err := CreateSambaShare(context.Background(), name, props); err != nil {
			t.Fatalf("CreateSambaShare(%s) error = %v", name, err)
		}
		if props["path"] != path {
			t.Fatalf("caller's path changed to %q", props["path"])
		}
	}
	if err := UpdateSambaShare(context.Background(), "Slash", "Slash", map[string]string{"path": base + "/b/"}); err != nil {
		t.Fatalf("UpdateSambaShare() error = %v", err)
	}

	sections, err := parseSmbConf()
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"DotDot": base + "/b", "Slash": base + "/b"} {
		if got := sections[name]["path"]; got != want {
			t.Errorf("[%s] path = %q, want %q", name, got, want)
		}
	}
	if _, err := os.Stat(filepath.Join(base, "a")); !os.IsNotExist(err) {
		t.Fatalf("a folder was made for the name before .. (stat err = %v)", err)
	}
	if data, err := os.ReadFile(confFile); err != nil || strings.Contains(string(data), "..") {
		t.Fatalf("smb.conf keeps a ..: %q (err %v)", data, err)
	}
}

func TestSambaUpdateAndDeleteRejectReservedSections(t *testing.T) {
	confFile := useTempSmbConf(t)
	stubSambaAvailable(t, true, nil)
	stubSmbcontrolReload(t)

	if err := os.MkdirAll(filepath.Dir(confFile), 0o755); err != nil {
		t.Fatal(err)
	}
	orig := "[global]\n   workgroup = X\n"
	if err := os.WriteFile(confFile, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := DeleteSambaShare(context.Background(), "Global"); bridgeipc.StatusCode(err) != 403 {
		t.Fatalf("DeleteSambaShare(global) error = %v, want 403", err)
	}
	if err := UpdateSambaShare(context.Background(), "global", "Docs", map[string]string{"path": "/srv/docs"}); bridgeipc.StatusCode(err) != 403 {
		t.Fatalf("UpdateSambaShare(global) error = %v, want 403", err)
	}
	if data, err := os.ReadFile(confFile); err != nil || string(data) != orig {
		t.Fatalf("smb.conf changed: %q (err %v)", data, err)
	}
}

func TestSambaShareValidationErrorsAreBadRequests(t *testing.T) {
	ctx := context.Background()
	good := map[string]string{"path": "/srv/docs"}
	for name, err := range map[string]error{
		"bad name":      CreateSambaShare(ctx, "bad name!", good),
		"reserved name": CreateSambaShare(ctx, "global", good),
		"missing path":  CreateSambaShare(ctx, "Docs", map[string]string{}),
		"bad path":      CreateSambaShare(ctx, "Docs", map[string]string{"path": "relative\npath"}),
		"update path":   UpdateSambaShare(ctx, "Docs", "Docs", map[string]string{"path": "relative\npath"}),
	} {
		if bridgeipc.StatusCode(err) != 400 {
			t.Errorf("%s: error = %v, want 400", name, err)
		}
	}
}
