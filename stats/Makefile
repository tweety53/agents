.PHONY: test web-test web-build web-dist web-dist-unlocked build up down restart workspace-create workspace-remove

# internal/web and cmd/flowd //go:embed internal/web/dist and do not compile
# without it, so test builds the SPA first.
test: web-dist
	go test ./... -race -count=1

web-test: web/node_modules/.installed
	cd web && npm test

# npm ci empties a symlinked node_modules, which would wipe the shared directory.
web/node_modules/.installed: web/package-lock.json
	cd web && { test ! -L node_modules || { echo "refusing npm ci over a symlinked web/node_modules -- it empties the shared directory" >&2; exit 1; }; } && npm ci
	touch $@

# Vite builds into internal/web/dist (see web/vite.config.ts), not web/dist.
web-build: web/node_modules/.installed
	cd web && npm run build

# Rebuilds only when a web source changed. The `## lint` and `## test` sections run
# concurrently and each opens with `make -s web-dist`, so the check-and-build runs under
# an exclusive lockf(1) lock: a second caller waits, then finds dist up to date instead
# of running npm ci or vite into the same directories. The kernel drops the lock when
# its holder exits, however it dies. The lock file lives in the git dir, outside the
# trees the suites watch.
web-dist:
	@lockf -k "$$(git rev-parse --path-format=absolute --git-path web-build.lock 2>/dev/null || echo "$${TMPDIR:-/tmp}/flow-web-build.lock")" $(MAKE) -s web-dist-unlocked

web-dist-unlocked: internal/web/dist/index.html

internal/web/dist/index.html: $(shell find web/src -type f) web/index.html web/package.json web/node_modules/.installed
	$(MAKE) web-build

# go build ./... stays first: it compiles every library the -o lines skip, and
# a compile error fails before either bin/ artifact is rewritten. The -o lines
# make bin/flowd and bin/flow real files (go build ./... discards binaries).
# Nothing runs bin/flow-guard-hook; setup.sh global installs the hooks.
build: web-dist
	go build ./...
	go build -o bin/flowd ./cmd/flowd
	go build -o bin/flow  ./cmd/flow
	go build -o bin/flow-guard-hook ./cmd/flow-guard-hook

# Brings up the dedicated flow-postgres container (see docker-compose.yml).
# Does not touch any other compose stack running on this machine.
up:
	docker compose up -d

down:
	docker compose down

# Per-workspace database flow_<ID with - as _> in the flow-postgres container
# (the `create`/`remove` rows of .flow/project.md's `## workspace isolation`).
# ID is checked against [a-z0-9-] before it reaches a database name, and an
# empty one is refused so the shared `flow` database is never the target.
# Run as `make -C stats workspace-create ID=<id>`; re-running create is a no-op.
workspace-create:
	@case "$$ID" in ''|*[!abcdefghijklmnopqrstuvwxyz0123456789-]*) echo "ERROR: ID must be non-empty and match [a-z0-9-]" >&2; exit 2;; esac; \
	db="flow_$$(printf %s "$$ID" | tr - _)"; \
	have="$$(docker exec flow-postgres psql -U flow -d flow -tAc "select 1 from pg_database where datname = '$$db'")" || exit $$?; \
	[ "$$have" = 1 ] || { docker exec flow-postgres createdb -U flow "$$db" && echo "created $$db"; }

workspace-remove:
	@case "$$ID" in ''|*[!abcdefghijklmnopqrstuvwxyz0123456789-]*) echo "ERROR: ID must be non-empty and match [a-z0-9-]" >&2; exit 2;; esac; \
	docker exec flow-postgres dropdb -U flow --if-exists "flow_$$(printf %s "$$ID" | tr - _)"

# Rebuilds and restarts the LIVE stack. `build` is a prerequisite, not a recipe
# step, so a broken build fails with the running daemon still up. The kill is
# port-driven: whatever holds $(LIVE_PORT) is what a restart replaces. The
# daemon starts via `flow setup start-daemon` (launchd agent if loaded, else
# detached, logging to $(LIVE_LOG)). A detached live daemon harvests the real
# transcripts dir unattended (see .flow/project.md `## run`).
override LIVE_PORT := 4173
override LIVE_BIN := bin/flowd
override LIVE_LOG := /tmp/flow-live.log

# restart holds LIVE_MARKER from the kill until the new daemon answers; the
# client re-dials a refused connection while it is fresh (internal/client).
override LIVE_MARKER = $${TMPDIR:-/tmp}/flowd-$(LIVE_PORT).restarting

# The one `flow` path already on the operator PATH; deliberately not configurable.
override LIVE_CLI := $(HOME)/.local/bin/flow
# The checkout baked into the CLI as builtRepoRoot, as `flow setup`'s goBuild does, so
# flow-guard (a link to LIVE_CLI) finds the prompts with no setup run after a restart.
override REPO_ROOT := $(abspath $(CURDIR)/..)

restart: build
	# `up -d` only: never restart the store container (kills live writes).
	docker compose up -d
	# Half the behaviour lives in cmd/flow, which a daemon restart does not refresh,
	# and bin/flow is not on PATH.
	@mkdir -p $(dir $(LIVE_CLI))
	go build -ldflags "-X 'main.builtRepoRoot=$(REPO_ROOT)'" -o $(LIVE_CLI).tmp ./cmd/flow
	mv -f $(LIVE_CLI).tmp $(LIVE_CLI)
	@echo "restart: installed the flow CLI to $(LIVE_CLI)"
	@touch "$(LIVE_MARKER)"; \
	trap 'rm -f "$(LIVE_MARKER)"; exit 130' INT TERM; \
	pid="$$(lsof -ti tcp:$(LIVE_PORT) -sTCP:LISTEN 2>/dev/null | head -1)"; \
	if [ -n "$$pid" ]; then \
		echo "restart: stopping flowd $$pid on :$(LIVE_PORT)"; \
		kill "$$pid" 2>/dev/null; \
		for i in $$(seq 1 300); do \
			kill -0 "$$pid" 2>/dev/null || break; \
			sleep 0.1; \
		done; \
		if kill -0 "$$pid" 2>/dev/null; then \
			echo "restart: flowd $$pid did not exit within 30s -- still holding :$(LIVE_PORT)" >&2; \
			rm -f "$(LIVE_MARKER)"; \
			exit 1; \
		fi; \
	else \
		echo "restart: nothing was listening on :$(LIVE_PORT) -- starting a daemon that was not previously running"; \
	fi
	# Started through the launchd agent when it is loaded, so flowd keeps the agent's
	# EnvironmentVariables (FLOWD_JIRA_*); a hand start inherits this shell's environment
	# and comes up without Jira (cmd/flow/setup_daemon.go).
	@$(LIVE_CLI) setup start-daemon ./$(LIVE_BIN) $(LIVE_LOG)
	@echo "restart: waiting for flowd to answer on :$(LIVE_PORT)"
	@trap 'rm -f "$(LIVE_MARKER)"; exit 130' INT TERM; \
	for i in $$(seq 1 60); do \
		curl -sf http://127.0.0.1:$(LIVE_PORT)/api/v1/changes >/dev/null 2>&1 && \
			{ echo "restart: ready on http://127.0.0.1:$(LIVE_PORT)"; rm -f "$(LIVE_MARKER)"; exit 0; }; \
		sleep 1; \
	done; \
	echo "restart: flowd did not answer on :$(LIVE_PORT) within 60s -- see the log named above" >&2; \
	rm -f "$(LIVE_MARKER)"; \
	exit 1
	# The `flow` on PATH is rebuilt with this checkout baked in and
	# `flow-guard` is relinked to it (installGuardBinary, cmd/flow/setup.go),
	# by the same builder `setup.sh global` uses.
	# Last, after flowd is back: a failure here never leaves the CLI and
	# daemon split.
	FLOW_SETUP_REPO_ROOT=$(abspath ..) $(LIVE_CLI) setup guard-binary
