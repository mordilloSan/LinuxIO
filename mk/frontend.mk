# Frontend dependencies, lint, type-check, unit and browser tests, and builds.
# Quality-gate lanes that combine these live in quality.mk.

frontend_placeholder_files := \
	$(backend_frontend_dir)/.vite/manifest.json \
	$(backend_frontend_dir)/manifest.json \
	$(backend_frontend_dir)/favicon-1.png \
	$(backend_frontend_dir)/assets/index-mock.js

##@ Toolchain setup|green
setup-frontend: $(frontend_install_stamp) # Install frontend dependencies (npm i)
	@:

$(frontend_install_stamp): $(frontend_dir)/package.json $(frontend_dir)/package-lock.json
	@set -e
	echo ""
	echo "📦 Installing frontend dependencies..."
	cd "$(frontend_dir)" && npm install --silent
	@test -f "$@"
	@echo "✅ Frontend dependencies installed!"

update-deps: ensure-node ## Choose frontend upgrades, then install, audit and fix if needed
	@echo ""
	@echo "📦 Select frontend dependency upgrades"
	@"$(scripts_dir)/update-deps.sh" "$(frontend_dir)"

audit-fix-frontend: ensure-node setup-frontend ## Apply npm audit fixes to the frontend lockfile, with no upgrade picker
	@cd "$(frontend_dir)" && npm audit fix --no-fund

# CI installs are immutable and linting is read-only. Keep `setup-frontend`/`lint` as
# the developer workflow: those targets intentionally use npm install and
# auto-fixing lint tools so local changes can be repaired in place.
ci-frontend-deps: # Install frontend dependencies from the lockfile (npm ci)
	@command -v npm >/dev/null 2>&1 || { echo "❌ npm is required (use actions/setup-node in CI)." >&2; exit 1; }
	@echo "📦 Installing frontend dependencies from the lockfile..."
	@cd "$(frontend_dir)" && npm ci --no-audit --no-fund

##@ Quality checks|green
lint: ensure-node setup-frontend ## Run OXLint + Oxfmt (frontend)
	@$(MAKE) --no-print-directory lint-only

lint-only: # Run frontend lint without setup prerequisites
	@echo ""
	@$(PRINTC) "$(COLOR_CYAN)🔎 Running Oxlint + Oxfmt (auto-fix)...$(COLOR_RESET)"
	@"$(scripts_dir)/lint-frontend.sh" fix "$(frontend_dir)"

format-frontend: ensure-node setup-frontend ## Run Oxfmt alone (frontend), even while Oxlint fails
	@"$(scripts_dir)/lint-frontend.sh" format "$(frontend_dir)"

lint-ci: ci-frontend-deps # Install locked frontend deps and run read-only lint
	@"$(scripts_dir)/lint-frontend.sh" check "$(frontend_dir)"

tsc: ensure-node setup-frontend ## Type-check with TypeScript (frontend)
	@$(MAKE) --no-print-directory tsc-only

tsc-only: # Run TypeScript checks without setup prerequisites
	@$(PRINTC) "$(COLOR_CYAN)🔎 Running TypeScript type checks...$(COLOR_RESET)"
	@cd "$(frontend_dir)" && ./node_modules/.bin/tsc && $(PRINTC) "$(COLOR_GREEN)✅ TypeScript checks passed!$(COLOR_RESET)"

tsc-ci: ci-frontend-deps # Install locked frontend deps and run TypeScript checks
	@$(MAKE) --no-print-directory tsc-only

##@ Tests|green
test-frontend: ensure-node setup-frontend ## Run frontend unit tests only
	@$(MAKE) --no-print-directory test-frontend-only

test-frontend-only: # Run frontend unit tests without setup prerequisites
	@$(PRINTC) "$(COLOR_CYAN)🧪 Running frontend unit tests...$(COLOR_RESET)"
	@"$(scripts_dir)/test-frontend.sh" "$(frontend_dir)" "$(setsid_cmd)"

test-frontend-ci: ci-frontend-deps # Install locked frontend deps and run frontend tests
	@$(MAKE) --no-print-directory test-frontend-only

##@ Toolchain setup|green
setup-frontend-browser: ensure-node setup-frontend ## Install Playwright Chromium, which only the browser tests need
	@echo "🌐 Installing Playwright Chromium..."
	@cd "$(frontend_dir)" && ./node_modules/.bin/playwright install chromium
	@echo "✅ Playwright Chromium installed!"

##@ Tests|green
# Playwright lists the folders `install chromium` fills for the version in
# package.json; one that is missing means the download has not run for it, and
# every spec would fail on the same launch error after the frontend is built.
check-frontend-browser: ensure-node setup-frontend ## Check that the Playwright Chromium the browser tests start is installed
	@set -e
	@cd "$(frontend_dir)"
	@folders="$$(./node_modules/.bin/playwright install --dry-run chromium | awk '/Install location:/ { print $$3 }')"
	@[[ -n $$folders ]] || { echo "❌ playwright install --dry-run chromium named no install location" >&2; exit 1; }
	@for folder in $$folders; do
	@  [[ -d $$folder ]] && continue
	@  echo "❌ Playwright Chromium is not installed ($$folder is missing): run make setup-frontend-browser" >&2
	@  exit 1
	@done
	@echo "✅ Playwright Chromium is installed"

# Every line also goes to frontend_browser_log, replaced by each run, so the
# result of a test-full run outlives the terminal. Playwright writes to tee's
# pipe and so leaves its colours out; on a terminal it is told to keep them,
# and they are taken out of the log once the run ends.
frontend_browser_log := $(cache_dir)/test-logs/test-frontend-browser.log
test-frontend-browser: ensure-node setup-frontend check-frontend-browser ## Build frontend + run router browser tests
	@set -o pipefail
	@mkdir -p "$(dir $(frontend_browser_log))"
	@color=; if [[ -t 1 && -z $${NO_COLOR:-} ]]; then color=1; fi
	@(
	  set -e
	  cd "$(frontend_dir)"
	  echo "🏗️  Building the production frontend for chunk-boundary checks..."
	  ./node_modules/.bin/vite build --config config/vite.config.ts --configLoader native
	  echo "🌐 Running frontend browser tests..."
	  [[ -z $$color ]] || export FORCE_COLOR=1
	  ./node_modules/.bin/playwright test --config config/playwright.config.ts $(PLAYWRIGHT_ARGS)
	) 2>&1 | tee "$(frontend_browser_log)"
	@code=$$?
	@[[ -z $$color ]] || sed -i 's/\x1b\[[0-9;]*m//g' "$(frontend_browser_log)"
	@((code == 0)) || exit $$code
	@echo "✅ Frontend browser tests passed!"
	@echo "every line in full: $(patsubst $(repo_root)/%,%,$(frontend_browser_log))"

# Rewrites the screenshot baselines the styling gallery and dialog specs
# compare against. Run after a deliberate visual change, then review the PNG
# diff in git; the gallery does not need the production build.
update-frontend-screenshots: ensure-node setup-frontend ## Rewrite the browser screenshot baselines
	@echo "📸 Rewriting frontend screenshot baselines..."
	@cd "$(frontend_dir)" && ./node_modules/.bin/playwright test --config config/playwright.config.ts --update-snapshots=all src/test/browser/styling-gallery.spec.ts src/test/browser/dialog-styling.spec.ts
	@echo "✅ Screenshot baselines updated!"

##@ Quality checks|green
bundle-metrics: ## Report frontend bundle sizes after a Vite build (informational)
	@echo ""
	@echo "📊 Reporting frontend bundle metrics..."
	@cd "$(frontend_dir)" && npm run bundle:metrics

analyze: ensure-node setup-frontend ## Build frontend with bundle analysis enabled
	@echo ""
	@echo "🔬 Building frontend bundle analysis..."
	@cd "$(frontend_dir)" && npm run analyze && echo "✅ Frontend analysis built successfully!"

##@ Development|yellow
dev-prep: $(frontend_placeholder_files) # Create placeholder frontend assets for dev server

$(frontend_placeholder_files):
	@mkdir -p "$(@D)"
	@touch "$@"

##@ Build|yellow
build-vite: # Build frontend static assets (Vite)
	@echo ""
	@echo "🏗️  Building frontend..."
	@cd "$(frontend_dir)" && npm run build && echo "✅ Frontend built successfully!"
