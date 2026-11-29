package shares

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/mordilloSan/LinuxIO/backend/bridge/apischema"
	"github.com/mordilloSan/LinuxIO/backend/bridge/internal/bridgeipc"
	"github.com/mordilloSan/LinuxIO/backend/common/hostcmd"
)

// SELinux and the services LinuxIO shares folders with (docs/shared-folders.md,
// "SELinux"): the policy lets smbd and the rsync daemon reach only folders
// labelled for them, and a pool LinuxIO makes has no label at all. A boolean
// lifts that limit for the whole server. LinuxIO turns one on only when an
// administrator presses the button for it, and never turns one off.

// selinuxRoot is where selinuxfs is mounted; a var so tests can point it at
// a folder of their own.
var selinuxRoot = "/sys/fs/selinux"

// selinuxBooleans is the boolean of each service a request may name. The
// request never names a boolean itself.
var selinuxBooleans = map[string]string{
	"samba": "samba_export_all_rw",
	"rsync": "rsync_export_all_ro",
}

// setsebool runs setsebool with args and returns what it printed. A var so
// tests can stand in for it.
var setsebool = func(ctx context.Context, args ...string) ([]byte, error) {
	path, err := hostcmd.LookPath("setsebool")
	if err != nil {
		return nil, err
	}
	return exec.CommandContext(ctx, path, args...).CombinedOutput()
}

// selinuxBlocked reports whether SELinux is enforcing with boolean off. No
// SELinux, permissive mode or a policy without the boolean block nothing.
func selinuxBlocked(boolean string) (bool, error) {
	enforce, err := os.ReadFile(filepath.Join(selinuxRoot, "enforce"))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the SELinux mode: %w", err)
	}
	if strings.TrimSpace(string(enforce)) != "1" {
		return false, nil
	}
	value, err := os.ReadFile(filepath.Join(selinuxRoot, "booleans", boolean))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read SELinux boolean %s: %w", boolean, err)
	}
	// The file holds the value in force, then the one pending a commit.
	current, _, _ := strings.Cut(strings.TrimSpace(string(value)), " ")
	return current == "0", nil
}

// selinuxStatus reads whether SELinux keeps Samba and the rsync service out.
func selinuxStatus() (apischema.SELinuxStatus, error) {
	samba, err := selinuxBlocked(selinuxBooleans["samba"])
	if err != nil {
		return apischema.SELinuxStatus{}, err
	}
	rsync, err := selinuxBlocked(selinuxBooleans["rsync"])
	if err != nil {
		return apischema.SELinuxStatus{}, err
	}
	return apischema.SELinuxStatus{SambaBlocked: samba, RsyncBlocked: rsync}, nil
}

// AllowSELinux turns on the boolean of the service the request names, when
// SELinux blocks it, and returns the status as it then is.
func AllowSELinux(ctx context.Context, req apischema.SELinuxAllowRequest) (apischema.SELinuxStatus, error) {
	boolean, ok := selinuxBooleans[req.Service]
	if !ok {
		return apischema.SELinuxStatus{}, fmt.Errorf("%w: service %q", bridgeipc.ErrInvalidArgs, req.Service)
	}
	blocked, err := selinuxBlocked(boolean)
	if err != nil {
		return apischema.SELinuxStatus{}, err
	}
	if blocked {
		// -P writes it to the policy store too, so it holds after a reboot.
		args := []string{"-P", boolean, "on"}
		if output, runErr := setsebool(ctx, args...); runErr != nil {
			return apischema.SELinuxStatus{}, hostcmd.OutputError("setsebool", args, output, runErr)
		}
		slog.Info("SELinux boolean turned on", "boolean", boolean, "service", req.Service)
	}
	return selinuxStatus()
}
