import { readdirSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

import { defineConfig, devices } from "@playwright/test";

// The specs in src/test/vm run against LinuxIO installed in the test VMs.
// `make test-vm-browser` and `make test-vm-browser-rerun` list the VMs'
// addresses in LINUXIO_VM_URLS and set their login. There is one worker for
// each VM; a worker takes the next spec file and runs it against its own VM.
// Playwright loads this file in every worker process, with the worker's
// parallel index in TEST_PARALLEL_INDEX, so baseURL below is that worker's VM
// (src/test/vm/vm.ts does the same for the rig commands).
//
// Each spec file is a project of its own, specs-NAME, which `make
// test-vm-browser` selects with --project=specs-*. A worker runs the tests of
// one project, so each file starts in a new worker on its VM's slot, and the
// worker's first fixture (freshVm in vm.ts) puts the VM back to the build's
// installed snapshot before the file's beforeAll: no file starts from what
// another left.
//
// jobs-update.spec.ts is a project of its own, release-update: it installs
// package A from the VM's signed repository on a VM with no LinuxIO, updates
// it to B and leaves the VM changed for good, so it runs alone on a VM
// reverted to clean: `make test-vm-browser` runs it beside the specs project
// on a VM kept for it, or after the specs in a run of few VMs (mk/vm.mk).
const vmUrls = (process.env.LINUXIO_VM_URLS ?? "")
  .trim()
  .split(/\s+/)
  .filter(Boolean);
const configDirectory = path.dirname(fileURLToPath(import.meta.url));
const frontendRoot = path.resolve(configDirectory, "..");
const repositoryRoot = path.resolve(frontendRoot, "..");
// Playwright empties a project's folder as its run starts. test-vm-all gives
// each of its runs a folder of its own (LINUXIO_VM_RESULTS_DIR), so Fedora's
// run does not delete the screenshot and trace of a failure on Ubuntu, and
// the release-update project has one beside the specs', which may still run.
const resultsDir =
  process.env.LINUXIO_VM_RESULTS_DIR ||
  path.join(repositoryRoot, ".cache/playwright/vm-results");
const testDir = path.join(frontendRoot, "src/test/vm");
const specFiles = readdirSync(testDir)
  .filter((file) => file.endsWith(".spec.ts") && file !== "jobs-update.spec.ts")
  .sort();

export default defineConfig({
  forbidOnly: Boolean(process.env.CI),
  fullyParallel: false,
  outputDir: resultsDir,
  projects: [
    ...specFiles.map((file) => ({
      name: `specs-${file.slice(0, -".spec.ts".length)}`,
      testMatch: `**/${file}`,
      use: { ...devices["Desktop Chrome"] },
    })),
    {
      name: "release-update",
      outputDir: `${resultsDir}-release-update`,
      testMatch: "**/jobs-update.spec.ts",
      use: { ...devices["Desktop Chrome"] },
    },
  ],
  // Names the VM of every result and draws what each VM runs (vm-reporter.ts).
  reporter: [[path.join(configDirectory, "vm-reporter.ts")]],
  // A spec file runs whole on one VM on purpose: its tests build on each other.
  reportSlowTests: null,
  testDir,
  timeout: 60_000,
  use: {
    baseURL: vmUrls[Number(process.env.TEST_PARALLEL_INDEX ?? 0)],
    // The VM serves LinuxIO's self-signed certificate.
    ignoreHTTPSErrors: true,
    // A goto the page's own redirect crossed never ended (2026-12-11): it
    // fails instead, and a retry around it gets its next try.
    navigationTimeout: 60_000,
    screenshot: "only-on-failure",
    trace: "retain-on-failure",
  },
  workers: Math.max(1, vmUrls.length),
});
