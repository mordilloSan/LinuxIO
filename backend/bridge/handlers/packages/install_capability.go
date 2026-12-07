package packages

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/mordilloSan/LinuxIO/backend/bridge/apischema"
	"github.com/mordilloSan/LinuxIO/backend/bridge/handlers/capabilities"
	"github.com/mordilloSan/LinuxIO/backend/bridge/handlers/docker"
	"github.com/mordilloSan/LinuxIO/backend/bridge/internal/bridgeipc"
	"github.com/mordilloSan/LinuxIO/backend/bridge/internal/runtime"
	"github.com/mordilloSan/LinuxIO/backend/common/osrelease"
	"github.com/mordilloSan/LinuxIO/backend/common/session"
	"github.com/mordilloSan/LinuxIO/backend/common/systemd"
)

// InstallCapabilityProgress is reported on the task event stream so the UI
// can show what stage we're in. Percentage is a single global 0-100 value that
// only moves forward across stages (it never resets per stage). Frontend
// mirrors this shape.
type InstallCapabilityProgress struct {
	Stage      string                   `json:"stage"`
	Message    string                   `json:"message"`
	Percentage *uint32                  `json:"percentage,omitzero"`
	Output     *InstallCapabilityOutput `json:"output,omitzero"`
}

// InstallCapabilityOutput is one ordered record from a capability installer.
// stdout/stderr records retain the bytes read from the command, including line
// endings. A status record is synthesized progress (including PackageKit
// transaction updates), never literal command output.
type InstallCapabilityOutput struct {
	Stream string `json:"stream"` // "status", "stdout", or "stderr"
	Text   string `json:"text"`
}

func (p InstallCapabilityProgress) ProgressEnvelope() bridgeipc.TaskProgress {
	var percentage *int
	if p.Percentage != nil {
		value := int(*p.Percentage)
		percentage = &value
	}
	return bridgeipc.TaskProgress{
		Percentage: percentage,
		Phase:      p.Stage,
		Message:    p.Message,
		Detail:     p,
	}
}

const (
	stageResolve        = "resolve"
	stageInstallPackage = "install_package"
	stagePostInstall    = "post_install"
	stageEnableService  = "enable_service"
	stageStartService   = "start_service"
	stageWaitActive     = "wait_service_active"
	stageDetect         = "detect"
)

// Global progress checkpoints (0-100). Each stage occupies a slice of the bar;
// the package step is the only one with sub-progress, with PackageKit's 0-100
// transaction percentage rescaled into [pctInstallStart, pctInstallEnd]. The
// final jump to 100 is owned by the task result handler on the frontend.
const (
	pctResolve      uint32 = 3
	pctInstallStart uint32 = 5
	pctInstallEnd   uint32 = 85
	pctPostInstall  uint32 = 86
	pctEnable       uint32 = 87
	pctStart        uint32 = 90
	pctWait         uint32 = 94
	pctDetect       uint32 = 98
)

const (
	serviceActiveTimeout = 15 * time.Second
	detectRetryTimeout   = 5 * time.Second
	detectRetryInterval  = 300 * time.Millisecond
)

var (
	capabilitySpecByName        = capabilities.CapabilitySpecByName
	capabilityDistroFamily      = detectDistroFamily
	capabilityInstallPackage    = InstallByName
	capabilityEnableService     = systemd.EnableUnit
	capabilityStartService      = systemd.StartUnit
	capabilityWaitServiceActive = waitUnitActive
	capabilityDetectWithRetry   = detectWithRetry
)

func capabilityInstallBindings(rt runtime.Runtime) apischema.BindingSet {
	run := func(ctx context.Context, task *bridgeipc.Task, req apischema.CapabilityRequest) (apischema.InstallCapabilityResult, error) {
		var user session.User
		if rt.Session != nil {
			user = rt.Session.User
		}
		return runInstallCapabilityTask(ctx, task, user, req)
	}
	return apischema.Bindings(
		apischema.MutationTask("system.install_capability", run, apischema.Privileged(), apischema.Progress[InstallCapabilityProgress](), apischema.WithTaskMetadata(func(req apischema.CapabilityRequest) bridgeipc.TaskMetadata {
			return bridgeipc.TaskMetadata{Identity: []string{req.Capability}, Label: "Installing " + req.Capability, Capability: req.Capability}
		}), apischema.Exclusive()),
	)
}

func runInstallCapabilityTask(ctx context.Context, task *bridgeipc.Task, user session.User, req apischema.CapabilityRequest) (apischema.InstallCapabilityResult, error) {
	name := strings.TrimSpace(req.Capability)
	if name == "" {
		return apischema.InstallCapabilityResult{}, fmt.Errorf("%w: capability name", bridgeipc.ErrInvalidArgs)
	}

	result, err := installCapability(ctx, task, user, name)
	if err != nil {
		if ctx.Err() != nil {
			return apischema.InstallCapabilityResult{}, context.Canceled
		}
		return apischema.InstallCapabilityResult{}, err
	}
	return result, nil
}

func installCapability(ctx context.Context, task *bridgeipc.Task, user session.User, name string) (apischema.InstallCapabilityResult, error) {
	spec, ok := capabilitySpecByName(name)
	if !ok {
		return apischema.InstallCapabilityResult{}, fmt.Errorf("unknown capability %q", name)
	}
	if spec.Install == nil {
		return apischema.InstallCapabilityResult{}, fmt.Errorf("capability %q is not installable from the UI", name)
	}

	family := capabilityDistroFamily()
	pkg := pickByFamily(family, spec.Install.PackageDebian, spec.Install.PackageRHEL)
	service := pickByFamily(family, spec.Install.ServiceDebian, spec.Install.ServiceRHEL)

	if err := checkCapabilityInstallPrerequisites(ctx, task, spec); err != nil {
		return apischema.InstallCapabilityResult{}, err
	}

	if err := installCapabilityComponent(ctx, task, user, spec.Install.OptionalComponent); err != nil {
		return apischema.InstallCapabilityResult{}, fmt.Errorf("install %s: %w", spec.LogName, err)
	}

	warning, err := installCapabilityDependencies(ctx, task, family, name, spec.LogName, pkg, spec.Install)
	if err != nil {
		return apischema.InstallCapabilityResult{}, err
	}

	if spec.Install.PostInstall != nil {
		if err := runCapabilityPostInstall(ctx, task, spec.Install.PostInstall); err != nil {
			return apischema.InstallCapabilityResult{}, err
		}
	}

	// A capability may name several units, as its packages are named. Each
	// stage goes through all of them, so the progress only moves forward.
	units := strings.Fields(service)
	if spec.Install.EnableService {
		for _, unit := range units {
			reportProgress(task, stageEnableService, fmt.Sprintf("Enabling %s", unit), pctEnable)
			slog.Debug("enabling capability service", "capability", name, "unit", unit)
			if err := capabilityEnableService(ctx, unit); err != nil {
				return apischema.InstallCapabilityResult{}, fmt.Errorf("enable %s: %w", unit, err)
			}
		}
	}
	for _, unit := range units {
		reportProgress(task, stageStartService, fmt.Sprintf("Starting %s", unit), pctStart)
		slog.Debug("starting capability service", "capability", name, "unit", unit)
		if err := capabilityStartService(ctx, unit); err != nil {
			return apischema.InstallCapabilityResult{}, fmt.Errorf("start %s: %w", unit, err)
		}
	}
	for _, unit := range units {
		reportProgress(task, stageWaitActive, fmt.Sprintf("Waiting for %s to become active", unit), pctWait)
		if err := capabilityWaitServiceActive(ctx, unit, serviceActiveTimeout); err != nil {
			return apischema.InstallCapabilityResult{}, err
		}
	}

	reportProgress(task, stageDetect, fmt.Sprintf("Verifying %s", spec.LogName), pctDetect)
	available, errMsg := capabilityDetectWithRetry(ctx, spec, user, detectRetryTimeout)
	slog.Info("capability installed", "capability", name, "available", available)
	return apischema.InstallCapabilityResult{
		Available: available,
		Error:     apischema.Optional(errMsg),
		Warning:   apischema.Optional(warning),
	}, nil
}

// packageHookTimeout bounds the step a package hook runs after the package
// step, which runs past a cancelled install.
const packageHookTimeout = 30 * time.Second

// installCapabilityDependencies installs the packages and returns the
// warnings for the result. Where the package installed is the spec's Debian
// one, the spec's package hook runs around the package step: it prepares
// right before it, and its step after it always runs, whatever the package
// step's outcome, so what the hook holds is let go.
func installCapabilityDependencies(ctx context.Context, task *bridgeipc.Task, family, name, logName, packageList string, spec *capabilities.InstallSpec) (warning string, err error) {
	if spec.PackageHookDebian != nil && packageList == spec.PackageDebian {
		after, hookErr := spec.PackageHookDebian(ctx)
		if hookErr != nil {
			return "", fmt.Errorf("prepare the %s install: %w", packageList, hookErr)
		}
		if after != nil {
			// The named results are the package step's outcome here.
			defer func() { warning, err = finishPackageHook(ctx, task, packageList, after, warning, err) }()
		}
	}
	if err := installCapabilityPackages(ctx, task, name, packageList); err != nil {
		return "", err
	}
	return installOptionalCapabilityPackage(ctx, task, family, logName, spec)
}

// finishPackageHook runs a package hook's step after the package step, on a
// context a cancelled install does not reach, and merges its outcome with
// the package step's: its warning joins the result's, and its error fails
// the install, beside the package step's error or, when the package went
// in, saying so. The two errors are joined on one line, since the
// Capabilities row and the toast show the text.
func finishPackageHook(ctx context.Context, task *bridgeipc.Task, packageList string, after func(context.Context) (string, error), warning string, installErr error) (string, error) {
	if installErr == nil {
		reportProgress(task, stagePostInstall, fmt.Sprintf("Finishing the %s install", packageList), pctPostInstall)
	}
	hookCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), packageHookTimeout)
	defer cancel()
	hookWarning, hookErr := after(hookCtx)
	if hookErr != nil && ctx.Err() != nil {
		// A job whose context was cancelled reports only context.Canceled
		// (runInstallCapabilityTask), so the text returned here never
		// reaches the admin: the log keeps it. The error is still returned,
		// so the install does not go on and the job does not end completed.
		slog.Warn("package hook failed after a cancelled install", "package", packageList, "error", hookErr)
	}
	switch {
	case installErr != nil && hookErr != nil:
		return "", fmt.Errorf("%w; %w", installErr, hookErr)
	case installErr != nil:
		return "", installErr
	case hookErr != nil:
		return "", fmt.Errorf("%s was installed: %w", packageList, hookErr)
	}
	return strings.TrimSpace(warning + " " + hookWarning), nil
}

func installCapabilityPackages(ctx context.Context, task *bridgeipc.Task, capabilityName string, packageList string) error {
	packages := strings.Fields(packageList)
	if len(packages) == 0 {
		return nil
	}
	reportProgress(task, stageResolve, fmt.Sprintf("Looking up %s", packageList), pctResolve)
	for idx, packageName := range packages {
		installStart, installEnd := packageInstallProgressRange(idx, len(packages))
		reportProgress(task, stageInstallPackage, fmt.Sprintf("Installing %s", packageName), installStart)
		slog.Debug("installing capability package", "capability", capabilityName, "package", packageName)
		if err := capabilityInstallPackage(ctx, packageName, capabilityInstallReporter(task, packageName, installStart, installEnd)); err != nil {
			return fmt.Errorf("install %s: %w", packageName, err)
		}
		reportProgress(task, stageInstallPackage, fmt.Sprintf("Installed %s", packageName), installEnd)
	}
	return nil
}

func installOptionalCapabilityPackage(ctx context.Context, task *bridgeipc.Task, family, capabilityName string, spec *capabilities.InstallSpec) (string, error) {
	if !isRHELFamily(family) || spec == nil || strings.TrimSpace(spec.OptionalPackageRHEL) == "" {
		return "", nil
	}

	packageName := strings.TrimSpace(spec.OptionalPackageRHEL)
	reportProgress(task, stageInstallPackage, fmt.Sprintf("Installing optional package %s", packageName), pctInstallEnd)
	slog.Debug("installing optional capability package", "capability", capabilityName, "package", packageName)
	err := capabilityInstallPackage(ctx, packageName, capabilityInstallReporter(task, packageName, pctInstallEnd, pctInstallEnd))
	if err == nil {
		reportProgress(task, stageInstallPackage, fmt.Sprintf("Installed optional package %s", packageName), pctInstallEnd)
		return "", nil
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	detail := fmt.Sprintf("Optional package %s could not be installed: %v", packageName, err)
	warning := strings.TrimSpace(spec.OptionalPackageRHELFailureWarning)
	if warning == "" {
		warning = fmt.Sprintf("Optional package %s was not installed; continuing without it.", packageName)
	}
	reportProgress(task, stageInstallPackage, detail+". "+warning, pctInstallEnd)
	return warning, nil
}

func runCapabilityPostInstall(ctx context.Context, task *bridgeipc.Task, command *capabilities.InstallCommand) error {
	if command == nil || strings.TrimSpace(command.Name) == "" {
		return nil
	}
	args := append([]string(nil), command.Args...)
	reportProgress(task, stagePostInstall, fmt.Sprintf("Running %s %s", command.Name, strings.Join(args, " ")), pctPostInstall)
	slog.Debug("running capability post-install command", "command", command.Name, "args", args)
	if err := runCapabilityCommand(ctx, command.Name, args, func(output InstallCapabilityOutput) {
		reportOutput(task, stagePostInstall, fmt.Sprintf("Running %s", command.Name), pctPostInstall, output)
	}); err != nil {
		return fmt.Errorf("run %s %s: %w", command.Name, strings.Join(args, " "), err)
	}
	return nil
}

var (
	capabilityCommandLookPath = exec.LookPath
	capabilityCommandExec     = exec.CommandContext
)

type capabilityProcessOutput struct {
	mu      sync.Mutex
	readErr error
	report  func(InstallCapabilityOutput)
	stderr  bytes.Buffer
}

const (
	// capabilityWaitDelay bounds how long Wait lingers on output pipes after
	// the direct child exits or is cancelled.
	capabilityWaitDelay = 5 * time.Second

	capabilityOutputChunkBytes = 8 << 10
	capabilityErrorTailBytes   = 16 << 10
)

func (o *capabilityProcessOutput) appendStderr(chunk []byte) {
	if len(chunk) >= capabilityErrorTailBytes {
		o.stderr.Reset()
		_, _ = o.stderr.Write(chunk[len(chunk)-capabilityErrorTailBytes:])
		return
	}
	if overflow := o.stderr.Len() + len(chunk) - capabilityErrorTailBytes; overflow > 0 {
		retained := append([]byte(nil), o.stderr.Bytes()[overflow:]...)
		o.stderr.Reset()
		_, _ = o.stderr.Write(retained)
	}
	_, _ = o.stderr.Write(chunk)
}

func (o *capabilityProcessOutput) read(stream string, reader io.Reader) {
	buf := bufio.NewReaderSize(reader, capabilityOutputChunkBytes)
	for {
		chunk, err := buf.ReadSlice('\n')
		if len(chunk) > 0 {
			o.mu.Lock()
			if stream == "stderr" {
				o.appendStderr(chunk)
			}
			if o.report != nil {
				o.report(InstallCapabilityOutput{Stream: stream, Text: string(chunk)})
			}
			o.mu.Unlock()
		}
		if err == nil || errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if !errors.Is(err, io.EOF) {
			o.mu.Lock()
			if o.readErr == nil {
				o.readErr = err
			}
			o.mu.Unlock()
		}
		return
	}
}

func (o *capabilityProcessOutput) commandError(ctx context.Context, name string, waitErr error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.readErr != nil {
		return fmt.Errorf("read %s output: %w", name, o.readErr)
	}
	if waitErr == nil {
		return nil
	}
	message := strings.TrimSpace(o.stderr.String())
	if message != "" {
		return fmt.Errorf("%s: %w: %s", name, waitErr, message)
	}
	return fmt.Errorf("%s: %w", name, waitErr)
}

// runCapabilityCommand executes a capability-owned command while forwarding
// stdout and stderr as separate records. Each pipe has an owner goroutine and
// the command is always context-bound, so cancellation closes the process and
// lets both readers exit before the function returns.
func runCapabilityCommand(ctx context.Context, name string, args []string, report func(InstallCapabilityOutput)) error {
	path, err := capabilityCommandLookPath(name)
	if err != nil {
		return fmt.Errorf("resolve %s: %w", name, err)
	}
	return runCapabilityProcess(ctx, capabilityCommandExec(ctx, path, args...), name, report)
}

// runCapabilityProcess starts a prepared, context-bound cmd and streams its
// output the way runCapabilityCommand describes. The streams are plain
// writers so cmd.Wait (bounded by WaitDelay) closes the pipes even when a
// grandchild inherited them, and cancellation signals the whole process group
// so apt-get/dnf children stop with their shell.
func runCapabilityProcess(ctx context.Context, cmd *exec.Cmd, name string, report func(InstallCapabilityOutput)) error {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	// Setsid (set for session-user commands) already makes the child a group leader.
	cmd.SysProcAttr.Setpgid = !cmd.SysProcAttr.Setsid
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	}
	cmd.WaitDelay = capabilityWaitDelay

	stdoutR, stdoutW := io.Pipe()
	stderrR, stderrW := io.Pipe()
	cmd.Stdout, cmd.Stderr = stdoutW, stderrW

	output := &capabilityProcessOutput{report: report}
	var readers sync.WaitGroup
	read := func(stream string, reader *io.PipeReader) {
		defer readers.Done()
		output.read(stream, reader)
		_ = reader.Close()
	}
	readers.Add(2)
	go read("stdout", stdoutR)
	go read("stderr", stderrR)

	startErr := cmd.Start()
	var waitErr error
	if startErr == nil {
		waitErr = cmd.Wait()
	}
	_ = stdoutW.Close()
	_ = stderrW.Close()
	readers.Wait()
	if startErr != nil {
		return fmt.Errorf("start %s: %w", name, startErr)
	}
	return output.commandError(ctx, name, waitErr)
}

func checkCapabilityInstallPrerequisites(ctx context.Context, task *bridgeipc.Task, spec capabilities.CapabilitySpec) error {
	if !spec.Install.RequiresDocker {
		return nil
	}
	reportProgress(task, stageResolve, "Checking Docker availability", pctResolve)
	available, err := docker.CheckDockerAvailability(ctx)
	if err != nil {
		return fmt.Errorf("docker is required to install %s: %w", spec.LogName, err)
	}
	if !available {
		return fmt.Errorf("docker is required to install %s", spec.LogName)
	}
	return nil
}

func reportProgress(task *bridgeipc.Task, stage, message string, pct uint32) {
	reportProgressDetail(task, stage, message, pct, &InstallCapabilityOutput{Stream: "status", Text: message})
}

func reportOutput(task *bridgeipc.Task, stage, message string, pct uint32, output InstallCapabilityOutput) {
	if task == nil {
		return
	}
	// Literal installer output belongs to direct task watchers. Keeping it
	// transient avoids flooding the app-wide task event stream while preserving
	// bounded replay for a dialog that reconnects to the running task.
	task.ReportTransientProgress(InstallCapabilityProgress{
		Stage:      stage,
		Message:    message,
		Percentage: &pct,
		Output:     &output,
	}.ProgressEnvelope())
}

func reportProgressDetail(task *bridgeipc.Task, stage, message string, pct uint32, output *InstallCapabilityOutput) {
	if task == nil {
		return
	}
	task.ReportProgress(InstallCapabilityProgress{Stage: stage, Message: message, Percentage: &pct, Output: output})
}

func packageInstallProgressRange(index int, total int) (uint32, uint32) {
	if total <= 1 {
		return pctInstallStart, pctInstallEnd
	}
	span := pctInstallEnd - pctInstallStart
	start := pctInstallStart + uint32(index)*span/uint32(total)
	end := pctInstallStart + uint32(index+1)*span/uint32(total)
	return start, end
}

// scaleInstallPct maps PackageKit's 0-100 transaction percentage into one
// package's slice of the global package-step band.
func scaleInstallPct(pkgPct, start, end uint32) uint32 {
	if pkgPct > 100 {
		pkgPct = 100
	}
	return start + pkgPct*(end-start)/100
}

// capabilityInstallReporter adapts PackageKit update-signal frames (emitted by
// the shared awaitPackageUpdateSignals handlers) into the capability task's
// progress stream, carrying a single global percentage plus the current status.
func capabilityInstallReporter(task *bridgeipc.Task, pkg string, installStart uint32, installEnd uint32) pkgUpdateReporter {
	lastGlobal := installStart
	lastStatus := ""
	message := func() string {
		if lastStatus == "" {
			return fmt.Sprintf("Installing %s", pkg)
		}
		return fmt.Sprintf("Installing %s (%s)", pkg, lastStatus)
	}
	return func(p *PkgUpdateProgress) error {
		if p.Type == "output" {
			reportOutput(task, stageInstallPackage, message(), lastGlobal, InstallCapabilityOutput{Stream: "stdout", Text: p.Message + "\n"})
			return nil
		}
		changed := false
		if p.Percentage != nil && *p.Percentage <= 100 {
			lastGlobal = scaleInstallPct(*p.Percentage, installStart, installEnd)
			changed = true
		}
		if p.Status != "" {
			lastStatus = p.Status
			changed = true
		}
		if !changed {
			return nil
		}
		// PackageKit ticks update the phase/percentage header only. A status
		// output record per tick would flood the raw-output panel with the
		// transaction's per-dependency status churn.
		reportProgressDetail(task, stageInstallPackage, message(), lastGlobal, nil)
		return nil
	}
}

// waitUnitActive polls systemd until the unit reports "active" or fails. The
// systemd StartUnit task returns once the unit transitions, but for services
// whose readiness depends on something beyond systemd (e.g. avahi-daemon
// claiming its D-Bus name) we still need this poll before re-detecting.
func waitUnitActive(ctx context.Context, unit string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	var lastState string
	for {
		state, err := systemd.GetActiveState(ctx, unit)
		if err == nil {
			lastState = state
			switch state {
			case "active":
				return nil
			case "failed":
				return fmt.Errorf("unit %s entered failed state", unit)
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("unit %s did not become active within %s (last state: %s)", unit, timeout, lastState)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(detectRetryInterval):
		}
	}
}

// detectWithRetry re-runs the capability's detect function, as user for
// per-user capabilities, for up to `timeout`
// while it still reports unavailable. This covers the small window between a
// service becoming "active" and its public surface (D-Bus name, listening
// socket, etc.) being reachable from the detector.
func detectWithRetry(ctx context.Context, spec capabilities.CapabilitySpec, user session.User, timeout time.Duration) (bool, string) {
	deadline := time.Now().Add(timeout)
	var available bool
	var errMsg string
	for {
		available, errMsg = spec.DetectFor(ctx, user)
		if available {
			return true, ""
		}
		if time.Now().After(deadline) {
			return available, errMsg
		}
		select {
		case <-ctx.Done():
			return available, errMsg
		case <-time.After(detectRetryInterval):
		}
	}
}

// pickByFamily returns the Debian-side value for Debian-family hosts, or the
// RHEL-side value for RHEL-family hosts. Falls back to whichever is non-empty.
func pickByFamily(family, debian, rhel string) string {
	if isRHELFamily(family) && rhel != "" {
		return rhel
	}
	if family == "debian" && debian != "" {
		return debian
	}
	if debian != "" {
		return debian
	}
	return rhel
}

func isRHELFamily(family string) bool {
	switch strings.ToLower(strings.TrimSpace(family)) {
	case "rhel", "fedora", "centos", "rocky", "almalinux", "ol", "amzn":
		return true
	default:
		return false
	}
}

// detectDistroFamily reads /etc/os-release and classifies the host as either
// "debian" or "rhel" (the two families we know how to install for). Anything
// else defaults to "debian" — the wrong package name will surface as a clear
// resolve-failed error from PackageKit, which is better than silently doing
// nothing.
func detectDistroFamily() string {
	info, err := osrelease.Read()
	if err != nil {
		return "debian"
	}

	ids := append([]string{info.ID()}, info.IDLike()...)

	if slices.ContainsFunc(ids, isRHELFamily) {
		return "rhel"
	}
	return "debian"
}
