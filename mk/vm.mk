# The disposable test VM (linuxio-e2e on qemu:///system) and the tests that run
# in it. packaging/vm/linuxio-vm.sh does the work; its state lives in
# ~/.cache/linuxio-vm, never in git. docs/development/development.md, "Test VM".

vm_script := $(repo_root)/packaging/vm/linuxio-vm.sh
# DISTRO=fedora or debian selects the distribution, a profile in the script:
# Fedora's VMs are linuxio-e2e-fedora and ~/.cache/linuxio-vm-fedora, Debian
# 13's linuxio-e2e-debian, beside Ubuntu's. Without it, Ubuntu and the names
# it always had.
DISTRO ?=
export LINUXIO_VM_DISTRO := $(DISTRO)
# VM_RELEASE=noble selects the second Ubuntu VM (linuxio-e2e-noble, Ubuntu
# 24.04), kept for the root tests on an older kernel; with DISTRO=fedora,
# VM_RELEASE=44 selects the previous Fedora release (linuxio-e2e-fedora44),
# kept for the package's install, upgrade and removal.
VM_RELEASE ?=
export LINUXIO_VM_RELEASE := $(VM_RELEASE)
# There can be several VMs of a release, numbered from 1, so targets run side
# by side and the browser specs run on several at once. The test targets
# (test-vm-backend, test-vm-browser, test-vm-<suite>) pick free VMs when VM names
# none (pick in the script): one for a test-vm-<suite> run, and as many as the
# CPUs and the memory allow for the others (test-vm-backend no more than it has
# suites), or VMS. vm-create, vm-destroy and vm-ssh act on VM 1 or the one VM
# names; the other targets on every VM that exists, 1 to 9 (asked of the
# script once; when it fails it has said why, and 1 lets the recipe fail on
# the same cause), on VMs 1 to VMS when VMS is given, or on those VM names:
# one, or a list ('2 3') as a run that picked its VMs prints it.
VM ?=
export LINUXIO_VM_INDEX := $(if $(word 2,$(VM)),,$(VM))
# A command run on several VMs keeps each VM's output in vm-N-COMMAND.log
# here, and the browser specs every line of theirs in test-vm-browser.log
# (test-vm-browser-release-update.log for the release-update project).
export LINUXIO_VM_LOG_DIR = $(cache_dir)/test-logs
vm_existing = $(eval vm_existing := $(or $(shell "$(vm_script)" existing),1))$(vm_existing)
vm_given_vms = $(filter-out undefined,$(origin VMS))
vm_numbers = $(if $(VM),$(VM),$(if $(vm_given_vms),$(shell seq $(VMS)),$(vm_existing)))
# What a test run asks pick for: VMS when it was given, else the plan.
vm_want = $(if $(vm_given_vms),$(VMS),plan$(1))
# A recipe acts on vm_set, the VMs its shell locked: through each, or
# directly on the one VM that VM names (LINUXIO_VM_INDEX).
vm_all = "$(vm_script)" $(if $(filter 1,$(words $(VM))),,each "$$vm_set")
# Every target that starts a VM shuts it down when it ends, passed or failed,
# so nothing keeps running unused; the next target starts it again. VM_KEEP=1
# leaves it up, to look at a failure while its processes still run.
VM_KEEP ?=
vm_stop := $(if $(VM_KEEP),true,"$(vm_script)" stop)
vm_stop_all = $(if $(VM_KEEP),true,$(vm_all) stop)
# The VM that vm-create, vm-destroy and vm-ssh act on, and a test-vm-<suite> target
# given VM.
vm_one = $(if $(word 2,$(VM)),$(error VM='$(VM)' names several VMs; $@ acts on one),$(or $(VM),1))
# A target locks the VMs it acts on as the first line of its recipe, in the
# recipe's own shell, which holds the locks until the recipe ends
# (packaging/vm/vm-lock.sh says how). $(call vm_lock,NUMBERS,lock) takes the
# VMs NUMBERS all or none; $(call vm_lock,,pick WANT) picks free ones from 1
# to MOST_VMS. Both leave the VMs taken in vm_set. make vm-ssh VM_KEEP=1 takes
# vm_keep_lock instead.
vm_lock_lib := $(repo_root)/packaging/vm/vm-lock.sh
vm_lock = source "$(vm_lock_lib)" && vm_lock "$(vm_script)" $(2) $(1) || exit 1
vm_keep_lock = source "$(vm_lock_lib)" && vm_keep_lock "$(vm_script)" $(vm_one) || exit 1

##@ Test VM|yellow
# Whether this host can run the test VMs at all, before a target builds for
# them: virsh reaching qemu:///system, the default network, the two pools,
# and KVM.
# Every lack is named with what fixes it, which is make setup-vm for most.
check-vm-host: ## Check that this host has what the test VMs need (libvirt, its network and pool, KVM)
	@set -e
	@"$(vm_script)" host-check
	@echo "✅ This host can run the test VMs"

vm-create: ## Create the test VM (VM=2 for one more) from the Ubuntu 26.04 cloud image (DISTRO=fedora: Fedora 45, DISTRO=debian: Debian 13) and snapshot it as clean
	@$(call vm_lock,$(vm_one),lock)
	@"$(vm_script)" create

vm-install: build-nocheck ## Build LinuxIO, package it in the test VMs and install the package (PACKAGE_VERSION=... for another version)
	@$(call vm_lock,$(vm_numbers),lock)
	@trap '$(vm_stop_all)' EXIT
	@$(vm_all) install "$(bin_dir)"

vm-ssh: ## Run CMD='...' in the test VM over SSH (no CMD: a shell)
	@$(if $(VM_KEEP),$(vm_keep_lock),$(call vm_lock,$(vm_one),lock))
	@trap '$(vm_stop)' EXIT
	@"$(vm_script)" ssh $${CMD:+"$$CMD"}

vm-stop: ## Shut the test VMs down; their disks keep what is installed
	@$(call vm_lock,$(vm_numbers),lock)
	@$(vm_all) stop

vm-reset: ## Revert the test VMs to their clean snapshot and stop them
	@$(call vm_lock,$(vm_numbers),lock)
	@$(vm_all) reset

vm-update: ## Upgrade the packages in the test VMs' clean snapshot and take the snapshot again
	@$(call vm_lock,$(vm_numbers),lock)
	@$(vm_all) update

vm-destroy: ## Delete the test VM (VM=2 for another) and its volumes
	@$(call vm_lock,$(vm_one),lock)
	@"$(vm_script)" destroy

# The root test suites. Make builds their test binaries into vm_test_dir and
# the script's test command copies them into the VM and runs them as root,
# with the test name patterns the host targets use (quality.mk). The binaries
# are static (CGO_ENABLED=0), so they also run on the older glibc of
# VM_RELEASE=noble. A suite is a suite_NAME function in the script and a
# vm_build_NAME here (indexer installs the LinuxIO build instead), listed in
# vm_suites longest first. test-vm-backend writes SUITES into a queue the VMs
# share, each taking the next suite when it is free, so the long ones start
# first and the short ones fill in around them.
vm_test_dir := $(cache_dir)/vm
vm_suites := memory btrfs indexer docker packagekit relay userconfig filebrowser network
# Every distribution runs every suite and spec: what one cannot run skips
# itself there, with its reason (test.skip in the spec, t.Skip in the test).
SUITES ?= $(vm_suites)
# The bridge-to-job-host relay tests (backend/bridge/cmd/jobs_relay_test.go).
RELAY_ROOT_RUN := ^Test(Bridge(Forwards|Fails|Watch|Events|Reports)|PrivilegedBridgeUsesRootHost|Relay|UpdatePendingMessage)
# The memory suite's zram tool, the profile's when empty: zram-tools on Ubuntu,
# zram-generator on Fedora. ZRAM_PROVIDER=zram-generator on Ubuntu runs it with
# systemd's zram-generator, the Fedora and RHEL path, on a VM without
# zram-tools (run make vm-reset first). docs/memory.md, "Tests".
ZRAM_PROVIDER ?=
# BTRFS_REBUILD_DISKS=scsi runs the btrfs suite's rebuild tests on three SCSI
# disks with a WWN, attached for the suite (scsi-attach in the script), in
# place of the virtio disks vdc, vdd and vde. docs/development/development.md, "Test VM".
BTRFS_REBUILD_DISKS ?=
export LINUXIO_VM_BTRFS_REBUILD_DISKS := $(BTRFS_REBUILD_DISKS)
export LINUXIO_VM_BTRFS_RUN := $(BTRFS_INTEGRATION_RUN)
export LINUXIO_VM_FILEBROWSER_RUN := $(FILEBROWSER_ROOT_RUN)
export LINUXIO_VM_RELAY_RUN := $(RELAY_ROOT_RUN)
export LINUXIO_VM_DOCKER_RUN := $(DOCKER_UPDATE_RUN)
export LINUXIO_VM_ZRAM_PROVIDER := $(ZRAM_PROVIDER)
export LINUXIO_VM_BUILD_DIR := $(bin_dir)
# The version of the package install assembles in the VM (mk/package.mk).
export LINUXIO_VM_PACKAGE_VERSION := $(PACKAGE_VERSION)
# $(call vm_test_build,NAME,PACKAGE) builds PACKAGE's tests as NAME.test.
# Each build is a command of its own, ended by ;, so set -e stops at a failed
# one: it would let a failure early in an && list pass. It builds to a name of
# its own and renames, so a target beside it in this checkout that is copying
# NAME.test into its VM reads a whole file.
vm_test_build = (cd "$(backend_dir)" && $(GO_CMD_ENV) GOFLAGS="-buildvcs=false" CGO_ENABLED=0 "$(GO_BIN)" test -c -o "$(vm_test_dir)/$(1).test.$$$$" $(2) && mv -f "$(vm_test_dir)/$(1).test.$$$$" "$(vm_test_dir)/$(1).test");
vm_build_btrfs = $(call vm_test_build,btrfs,./common/btrfs) $(call vm_test_build,storage,./bridge/handlers/storage)
vm_build_memory = $(call vm_test_build,memory,./bridge/handlers/memory)
vm_build_filebrowser = $(call vm_test_build,filebrowser,./bridge/handlers/filebrowser) $(call vm_test_build,filebrowser-services,./bridge/handlers/filebrowser/services)
vm_build_relay = $(call vm_test_build,bridge-cmd,./bridge/cmd)
vm_build_docker = $(call vm_test_build,dockerupdate,./common/dockerupdate)
vm_build_network = $(call vm_test_build,hostbridge,./bridge/handlers/network/internal/hostbridge)
vm_build_userconfig = $(call vm_test_build,userconfig,./bridge/internal/userconfig)
vm_build_packagekit = $(call vm_test_build,packages,./bridge/handlers/packages)
# A wrong SUITES fails as make reads this file, before the build the indexer
# suite brings, and only for test-vm-backend.
ifneq ($(filter test-vm-backend%,$(MAKECMDGOALS)),)
ifeq ($(strip $(SUITES)),)
$(error SUITES is empty (the suites: $(vm_suites)))
endif
ifneq ($(filter-out $(vm_suites),$(SUITES)),)
$(error unknown SUITES: $(filter-out $(vm_suites),$(SUITES)) (the suites: $(vm_suites)))
endif
endif
# A wrong DISTRO, VM_RELEASE or ZRAM_PROVIDER fails the same way, before the
# builds of a VM target; the script checks them again.
ifneq ($(filter vm-% test-vm-%,$(MAKECMDGOALS)),)
ifneq ($(filter-out ubuntu fedora debian,$(DISTRO))$(word 2,$(DISTRO)),)
$(error unknown DISTRO '$(DISTRO)' (ubuntu, the default, fedora or debian))
endif
ifeq ($(strip $(DISTRO)),fedora)
ifneq ($(filter-out 45 44,$(VM_RELEASE))$(word 2,$(VM_RELEASE)),)
$(error unknown VM_RELEASE '$(VM_RELEASE)' for Fedora (45, the default, or 44))
endif
else ifeq ($(strip $(DISTRO)),debian)
ifneq ($(filter-out trixie,$(VM_RELEASE))$(word 2,$(VM_RELEASE)),)
$(error unknown VM_RELEASE '$(VM_RELEASE)' for Debian (trixie, the default))
endif
else ifneq ($(filter-out resolute noble,$(VM_RELEASE))$(word 2,$(VM_RELEASE)),)
$(error unknown VM_RELEASE '$(VM_RELEASE)' (resolute, the default, or noble))
endif
ifneq ($(filter-out zram-tools zram-generator,$(ZRAM_PROVIDER))$(word 2,$(ZRAM_PROVIDER)),)
$(error unknown ZRAM_PROVIDER '$(ZRAM_PROVIDER)' (zram-tools or zram-generator))
endif
ifeq ($(strip $(DISTRO)),fedora)
ifeq ($(strip $(ZRAM_PROVIDER)),zram-tools)
$(error Fedora has no zram-tools: use ZRAM_PROVIDER=zram-generator, the default there)
endif
endif
endif

# $(call vm_suite,SUITE) is the recipe of one test-vm-<suite> target. Without VM it
# picks a free VM, whose state it cannot know, so it brings it to clean first
# (prepare: created when missing, reverted); VM=N runs on that VM as it is.
define vm_suite
set -e
$(if $(VM),$(call vm_lock,$(vm_one),lock),$(call vm_lock,,pick 1))
trap '$(vm_stop)' EXIT
mkdir -p "$(vm_test_dir)"
$(vm_build_$(1))
$(if $(VM),,"$(vm_script)" prepare)
"$(vm_script)" test "$(vm_test_dir)" $(1)
endef

##@ Tests|green
# One target for each suite of vm_suites, so one suite needs no SUITES. The
# indexer suite installs the LinuxIO build, as test-vm-backend does for it.
vm_suite_targets := $(addprefix test-vm-,$(vm_suites))
quiet_aliases += $(addsuffix -quiet,$(vm_suite_targets))
test-vm-indexer: build-nocheck
$(vm_suite_targets): test-vm-%: ensure-go ## test-vm-<suite>: Run one root suite in a free test VM, reverted to clean first (VM=N: on that VM as it is). The suites: @SUITES@
	@$(call vm_suite,$*)

# As many free VMs as the host's threads and the memory allow, one for each suite at
# most, since a VM without a suite would only be reverted (pick); VMS=1 runs
# them one after another on one. Each is created when it is missing and
# reverted to clean, so a run starts from clean whatever ran before it, and
# the indexer suite finds no LinuxIO to refuse. The suites bring their own test binaries, so no build is
# installed. SUITES='docker relay' runs only those.
#
# make test-vm-all builds what its six runs test once (vm-all-build) and sets
# LINUXIO_VM_BUILT for them: its two lanes run side by side in this checkout,
# and a build by one would replace files the other is copying into its VMs.
LINUXIO_VM_BUILT ?=
test-vm-backend: ensure-go $(if $(LINUXIO_VM_BUILT),,$(if $(filter indexer,$(SUITES)),build-nocheck)) ## Pick free test VMs (one per suite at most, created when missing), revert them and run the root suites (SUITES=...) on them, each VM taking the next when free
	@set -e
	@$(if $(VM),$(call vm_lock,$(VM),lock),$(call vm_lock,,pick $(call vm_want,:$(words $(SUITES)))))
	@trap '$(vm_stop_all)' EXIT
	@$(if $(VM),echo "linuxio-vm: VM $(VM) for this run")
	@mkdir -p "$(vm_test_dir)"
	@$(if $(LINUXIO_VM_BUILT),,$(foreach suite,$(SUITES),$(vm_build_$(suite))))
	@printf '%s\n' $(SUITES) >"$(vm_test_dir)/queue"
	@$(vm_all) prepare
	@$(vm_all) test "$(vm_test_dir)"

# The update build the update specs publish as package B (jobs-phase5a.spec.ts,
# jobs-update.spec.ts): this tree with a version of its own (GIT_VERSION with
# +update), which `linuxio --version` reports, so the specs see which build
# runs. It keeps jobs.Protocol, as most releases do, so a job host of the
# installed build refuses its bridge only because the update replaced the
# host's binary. The build is a copy of the plain one with its Go binaries
# built again (linuxio-auth, in C, is the plain one's). docs/jobs.md, Testing.
vm_update_dir := $(cache_dir)/vm-update-build
vm_update_build := $(vm_update_dir)/build

##@ Test VM|yellow
vm-update-build: build-nocheck ## Build this tree again with a version of its own into .cache/vm-update-build/build, the build the update specs install
	@set -e
	@mkdir -p "$(vm_update_dir)"
	@rm -rf "$(vm_update_build)"
	@cp -a "$(bin_dir)" "$(vm_update_build)" && rm -rf "$(vm_update_build)/packages" "$(vm_update_build)/repo"
	@$(MAKE) --no-print-directory build-go-binaries BIN_DIR="$(vm_update_build)" SKIP_ENSURE_GO=1 \
	  GIT_VERSION="$(GIT_VERSION)+update"

# $(call vm_browser_specs,NUMBERS,ARGS[,ENV]) runs Playwright with ARGS on the
# VMs NUMBERS, one worker for each: a worker takes the next spec file and keeps
# to its own VM, which the three lists name in the same order. ENV is more
# variables for it. The VMs are running: test-vm-browser's install boots them,
# the rerun starts them, and the ip command starts one that is stopped.
define vm_browser_specs
urls="" passwords=""
for n in $(1); do
  urls="$$urls https://$$(LINUXIO_VM_INDEX=$$n "$(vm_script)" ip):8090"
  passwords="$$passwords $$(LINUXIO_VM_INDEX=$$n "$(vm_script)" password)"
done
(cd "$(frontend_dir)" && \
  LINUXIO_VM_NUMBERS="$(1)" LINUXIO_VM_URLS="$$urls" LINUXIO_VM_PASSWORDS="$$passwords" LINUXIO_VM_USER=linuxio-e2e $(3) \
  ./node_modules/.bin/playwright test --config config/playwright.vm.config.ts $(2))
endef
# The spec files, a Playwright project each (specs-NAME), so each starts in a
# worker of its own and, in test-vm-browser, from the installed snapshot
# (fresh in the script, playwright.vm.config.ts). Quoted, so the shell leaves
# the * to Playwright, which takes it as a wildcard.
vm_specs_project := '--project=specs-*'
# The spec files unless PLAYWRIGHT_ARGS names a project: release-update
# (jobs-update.spec.ts, package A to package B from the VM's signed
# repository) needs a VM reverted to clean, with no LinuxIO.
vm_specs_args = $(if $(findstring --project,$(PLAYWRIGHT_ARGS)),,$(vm_specs_project)) $(PLAYWRIGHT_ARGS)

test-vm-browser-rerun: ensure-node setup-frontend check-frontend-browser ## Rerun the browser specs against the test VMs as they are, without reverting or installing (test-vm-browser does both)
	@set -e
	@$(call vm_lock,$(vm_numbers),lock)
	@trap '$(vm_stop_all)' EXIT
	@$(vm_all) start
	@$(call vm_browser_specs,$$vm_set,$(vm_specs_args))

# The release-update project (jobs-update.spec.ts), with a log of its own: it
# installs package A of this build from the VM's signed repository on a VM
# with no LinuxIO and updates it to package B of the update build
# (LINUXIO_VM_UPDATE_BUILD) on the Updates page. It is four of a run's hundred
# or so minutes of tests, so a VM that does nothing else pays only in a run of
# vm_update_min VMs or more: such a run keeps its last VM clean for it
# (vm_update) and runs it beside the specs (vm_browser_full), and a smaller
# one runs it after them (vm_release_update).
vm_update_min := 6

# After the specs, alone on the first VM of the run reverted to clean. The
# other VMs of the run have nothing left to do, so they are shut down first
# (unless VM_KEEP) and leave their memory to the first VM's boot; one that
# does not shut down is left to the trap that ends the run.
define vm_release_update
vm_first=$${vm_set%% *}
$(if $(VM_KEEP),,for n in $$vm_set; do [[ $$n == "$$vm_first" ]] || LINUXIO_VM_INDEX=$$n "$(vm_script)" stop || true; done)
LINUXIO_VM_INDEX=$$vm_first "$(vm_script)" reset
$(call vm_browser_specs,$$vm_first,--project=release-update,LINUXIO_VM_LOG=test-vm-browser-release-update.log)
endef

# The whole of a run that is not narrowed: the specs on vm_specs and the
# release-update project on vm_update at the same time, or after them on the
# first VM when the run kept none for it. Beside the specs it writes to
# test-vm-browser-release-update.out in the log folder, shown once the specs'
# own report has ended, and it takes Ctrl-C back, which a background command
# of a shell without job control ignores. Neither stops the other: the run
# fails when one of them failed.
define vm_browser_full
if [[ -z $$vm_update ]]; then
$(call vm_browser_specs,$$vm_set,$(vm_specs_project))
$(vm_release_update)
else
mkdir -p "$$LINUXIO_VM_LOG_DIR"
update_out="$$LINUXIO_VM_LOG_DIR/test-vm-browser-release-update.out"
(
trap - INT QUIT
$(call vm_browser_specs,$$vm_update,--project=release-update,LINUXIO_VM_LOG=test-vm-browser-release-update.log)
) >"$$update_out" 2>&1 &
update_pid=$$! specs_code=0 update_code=0
(
$(call vm_browser_specs,$$vm_specs,$(vm_specs_project))
) || specs_code=$$?
wait "$$update_pid" || update_code=$$?
echo "linuxio-vm: the release-update spec, which ran on VM $$vm_update beside the specs:"
cat "$$update_out"
((specs_code == 0 && update_code == 0))
fi
endef

##@ Tests|green
# The whole run in one target: as many free VMs as the host's threads and the memory
# allow (pick; VMS=2 for two), each created when it is missing, reverted to clean and given
# this build, then the specs and the release-update spec (vm_browser_full). A run narrowed
# with PLAYWRIGHT_ARGS runs those specs only; one narrowed to
# --project=release-update reverts its VMs and installs nothing, since that
# spec starts from a VM with no LinuxIO. LINUXIO_VM_FRESH has prepare keep
# the installed snapshot and each spec file start from it (fresh in the
# script); test-vm-browser-rerun, which runs on the VMs as they are, sets it
# not.
test-vm-browser: export LINUXIO_VM_UPDATE_BUILD = $(vm_update_build)
test-vm-browser: export LINUXIO_VM_FRESH = 1
test-vm-browser: check-frontend-browser $(if $(LINUXIO_VM_BUILT),,build-nocheck vm-update-build) ensure-node setup-frontend ## Pick free test VMs (created when missing), revert them, install this build and run the browser specs and the release-update spec, which has a VM of its own in a run of six or more
	@set -e
	@$(if $(VM),$(call vm_lock,$(VM),lock),$(call vm_lock,,pick $(call vm_want)))
	@trap '$(vm_stop_all)' EXIT
	@$(if $(VM),echo "linuxio-vm: VM $(VM) for this run")
	@vm_specs="$$vm_set" vm_update=""
	@$(if $(PLAYWRIGHT_ARGS),,read -ra vm_list <<<"$$vm_set"; if (($${#vm_list[@]} >= $(vm_update_min))); then vm_specs="$${vm_set% *}" vm_update="$${vm_set##* }"; fi)
	@LINUXIO_VM_CLEAN="$$vm_update" $(vm_all) prepare $(if $(findstring --project=release-update,$(PLAYWRIGHT_ARGS)),,"$(bin_dir)")
	@$(if $(PLAYWRIGHT_ARGS),$(call vm_browser_specs,$$vm_set,$(vm_specs_args)),$(vm_browser_full))

# What the six runs of test-vm-all test, built once before them: LinuxIO, the
# update build and every root suite's test binaries.
vm-all-build: ensure-go ensure-node setup-frontend check-frontend-browser build-nocheck vm-update-build # Build once what the six runs of test-vm-all test
	@set -e
	@mkdir -p "$(vm_test_dir)"
	@$(foreach suite,$(vm_suites),$(vm_build_$(suite)))

# Everything the test VMs run: the root suites and the browser specs (with
# the release-update spec) on Ubuntu, Debian and Fedora, six runs of one build
# (vm-all-build). On a host that plans six VMs or more they go in two lanes
# side by side, the root suites of the three on two VMs and the browser specs
# of the three on the others, each lane one distribution after another
# (scripts/test-vm-all.sh); on a smaller host one after another. A failure
# does not end it, since none of the six needs
# another: each reverts its VMs, and each distribution has VMs of its own.
# Each writes its logs to a folder of its own under vm_all_logs, emptied as it
# starts, so the six keep theirs and a total read from one is that run's; a
# browser run's screenshots and traces go in its results/ there too.
# The run ends with each one's result and time and the totals of the browser
# runs, and fails when one failed. Ctrl-C ends it once the targets running
# stop, and the rest are shown as not run. It takes no SUITES,
# PLAYWRIGHT_ARGS or DISTRO: a narrowed run is a run of one of the six.
vm_all_logs := $(cache_dir)/test-logs/test-vm-all
test-vm-all: ## Run the root suites and the browser specs in the test VMs on Ubuntu, Debian and Fedora, the suites beside the specs where the host has the VMs, and end with the result of each
	@$(if $(filter command line environment,$(origin SUITES) $(origin PLAYWRIGHT_ARGS))$(strip $(DISTRO)),echo "❌ test-vm-all takes no SUITES or PLAYWRIGHT_ARGS or DISTRO: run test-vm-backend or test-vm-browser for a narrowed run" >&2; exit 1)
	@MAKE="$(MAKE)" "$(scripts_dir)/test-vm-all.sh" "$(repo_root)" "$(vm_all_logs)"
