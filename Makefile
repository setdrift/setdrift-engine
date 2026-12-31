# builds, tests, lints and releases setdrift, each target below says what it does
BIN := $(CURDIR)/bin
# the version stamped into the binary, override it like make build VERSION=v0.1.0
# its empty before the first tag, so the binary uses the version Go records
VERSION ?= $(shell git describe --tags --match 'v[0-9]*' --dirty 2>/dev/null)
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null)
# flags passed to the Go linker, stripping debug info and stamping the version and commit
LDFLAGS := -s -w \
	-X setdrift.io/setdrift-engine/internal/version.Version=$(VERSION) \
	-X setdrift.io/setdrift-engine/internal/version.Commit=$(COMMIT)

BUF_VERSION           := v1.75.0
PROTOC_GEN_GO_VERSION := v1.36.12
GOVULNCHECK_VERSION   := v1.10.0
# the size in MiB a release binary may not grow past, make size checks it
MAX_SIZE_MIB          := 30

# marks the targets as command names, not files
.PHONY: build plugin helm-plugin test redact-gate secret-bar golden scan hooks door docs generate notices lint vulncheck size size-deps tools clean release-snapshot e2e-setup e2e-up e2e-ready e2e-populate e2e-restore e2e-status e2e-down groundtruth-gate e2e-groundtruth e2e-groundtruth-catalog

build: ## Build bin/setdrift
	go build -ldflags "$(LDFLAGS)" -o $(BIN)/setdrift ./cmd/setdrift

plugin: build ## Build bin/kubectl-setdrift (runs as `kubectl setdrift`)
	cp $(BIN)/setdrift $(BIN)/kubectl-setdrift

helm-plugin: ## Package the Helm post-renderer plugin as bin/setdrift-chart-repo.tgz (helm plugin install --verify=false <file or URL>, since it is unsigned)
	mkdir -p $(BIN)
	COPYFILE_DISABLE=1 tar -C contrib/helm -czf $(BIN)/setdrift-chart-repo.tgz setdrift-chart-repo

test: ## Run all tests
	go test ./...

redact-gate: ## Run the redactor gates that need the network: popular charts, gitleaks fixtures and the 50 MB speed budget (scripts/redact-gate.sh)
	scripts/redact-gate.sh

secret-bar: ## Measure the redactor on the secret corpus in testdata/corpus/secret-bar, the release bar; after a fix, SECRETBAR_UPDATE=1 make secret-bar rewrites its baseline
	SECRETBAR_UPDATE=$(SECRETBAR_UPDATE) go test ./cmd/setdrift -run '^TestSecretBar$$' -count=1 -v

scan: ## Scan the whole history for credentials, personal information and cloud identifiers (scripts/secret-scan.sh)
	scripts/secret-scan.sh all

door: ## Run the test door, the cheap checks every new or changed test must pass (docs/contributing/test-door.md); the pre-push hook runs it
	go test ./internal/testguard -run '^TestDoor' -count=1

hooks: ## Turn on the git hooks in .githooks, the secret scan before every commit and push, and the test door before every push
	git config core.hooksPath .githooks

golden: ## Regenerate golden files after an intended output change, and deploy/agent/rbac.yaml after a chart RBAC change and deploy/gatekeeper/admission-policy.yaml after a change to the agent's, and the chart's role syncer policy after a change to internal/rolesync; review the diff
	go test ./pkg/pipeline -run TestGolden -update
	go test ./pkg/cloudread -run TestCloudReadGolden -update
	go test ./deploy/agent -run 'TestRBACFile|TestGatekeeperAdmissionPolicy' -update
	go test ./internal/rolesync -run TestPolicyTemplate -update

docs: ## Write what the code can into docs/cli/commands: a page for a new command, a section for a new flag, changed type lines; then fill in each part marked <!-- write this -->
	go test ./cmd/setdrift -run TestCommandPagesFlags -update
	go test ./internal/testguard -run '^TestDoorDoc$$' -update

generate: tools ## Regenerate Go code from proto/
	PATH="$(BIN):$$PATH" $(BIN)/buf generate

notices: ## Regenerate THIRD_PARTY_NOTICES after a dependency change
	scripts/third-party-notices.sh

lint: tools ## Lint Go and proto, and check license footers
	test -z "$$(gofmt -l .)" || (gofmt -l . && exit 1)
	go vet ./...
	$(BIN)/buf lint
	bash scripts/check-license-footers.sh
	BOUNCER_BASE_REQUIRED=1 go test ./internal/testguard -run '^TestBouncerOnlyShrinks$$' -count=1

vulncheck: $(BIN)/govulncheck ## Scan the built CLI for known vulnerabilities in Go and its dependencies
	go build -o $(BIN)/setdrift-vulncheck ./cmd/setdrift
	@# binary mode, since govulncheck source mode cant yet load the Go 1.27 standard library
	$(BIN)/govulncheck -mode=binary $(BIN)/setdrift-vulncheck

size: ## Check every release binary in dist/ is under MAX_SIZE_MIB (run make release-snapshot first)
	@# a call that makes the Go linker keep every exported method, like running a text/template, about doubles the binary
	@# this catches it in the change that adds it
	@# it measures the binaries goreleaser built, so CI builds each platform once
	@set -e; n=0; for f in dist/setdrift_*/setdrift dist/setdrift_*/setdrift.exe; do \
		[ -f "$$f" ] || continue; n=$$((n + 1)); \
		size=$$(wc -c < "$$f"); mib=$$((size / 1048576)); \
		echo "$${f#dist/}: $$mib MiB"; \
		if [ $$size -gt $$(( $(MAX_SIZE_MIB) * 1048576 )) ]; then \
			echo "$${f#dist/} is $$mib MiB, over the $(MAX_SIZE_MIB) MiB budget: see what grew with go tool nm -size -sort size" >&2; exit 1; \
		fi; \
	done; \
	if [ $$n -ne 6 ]; then echo "found $$n release binaries in dist/, expected 6: run make release-snapshot first" >&2; exit 1; fi

size-deps: ## Print how much of the binary each module takes, largest first (scripts/size-by-dep.sh); run before and after adding a dependency
	@scripts/size-by-dep.sh

# installs the pinned buf and protoc-gen-go into bin/
tools: $(BIN)/buf $(BIN)/protoc-gen-go

$(BIN)/govulncheck:
	GOBIN=$(BIN) go install golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION)

$(BIN)/buf:
	GOBIN=$(BIN) go install github.com/bufbuild/buf/cmd/buf@$(BUF_VERSION)

$(BIN)/protoc-gen-go:
	GOBIN=$(BIN) go install google.golang.org/protobuf/cmd/protoc-gen-go@$(PROTOC_GEN_GO_VERSION)

e2e-setup: ## Deploy the e2e reaper (once per account and region)
	test/e2e/cluster.sh setup

e2e-up: ## Start creating the e2e cluster in the background
	test/e2e/cluster.sh up

# the footprint measures only a session that installs SetDrift, E2E_STEPS naming split-steps.sh or E2E_FOOTPRINT=1, see e2e_installs_setdrift in test/e2e/e2e-lib.sh
e2e-ready: ## Create the e2e cluster if needed and wait until it is ready, and start measuring SetDrift's footprint on EKS when the session installs SetDrift; CLOUD=azure|gcp ups that standing fixture
	@case '$(CLOUD)' in all|aws) test/e2e/cluster.sh ensure ;; azure|gcp) test/e2e/testclusters.sh up '$(CLOUD)' fixture ;; *) echo "CLOUD is aws, azure or gcp" >&2; exit 2 ;; esac
	@case '$(CLOUD)' in all|aws) ;; *) exit 0 ;; esac; \
	installs=$$(test/e2e/footprint.sh installs --cloud eks) || exit 1; \
	case $$installs in \
	  yes) ctx=$$(test/e2e/cluster.sh context) && test/e2e/footprint.sh begin --context "$$ctx" --cluster "$${ctx%-admin}" --namespaces setdrift,setdrift-agent --keep auto --cloud eks || \
	    echo "WARNING: the footprint didn't start, make e2e-down fails on it, see test/e2e/footprint.sh" >&2 ;; \
	  no) echo "footprint: this session installs no SetDrift, so there's no footprint to measure" >&2 ;; \
	  *) echo "footprint.sh installs printed '$$installs'" >&2; exit 1 ;; \
	esac

e2e-populate: ## Install Argo CD, Flux, ESO and the fixtures (EKS only)
	@case '$(CLOUD)' in all|aws) ;; *) echo "e2e-populate is EKS only" >&2; exit 2 ;; esac
	$(MAKE) e2e-ready
	test/e2e/populate.sh

e2e-restore: ## Follow RESTORE.md into a second e2e cluster and check the result (~30 min)
	test/e2e/restore.sh

e2e-status: ## Show the e2e cluster's state and time until teardown
	test/e2e/cluster.sh status

e2e-down: ## Check SetDrift's footprint on EKS against its budget when one was begun, then tear the e2e cluster down now; CLOUD=azure|gcp downs that standing fixture
	@case '$(CLOUD)' in all|aws) ctx=$$(test/e2e/cluster.sh context) && test/e2e/footprint.sh end --cluster "$${ctx%-admin}" --cloud eks; rc=$$?; test/e2e/cluster.sh down && exit $$rc ;; azure|gcp) test/e2e/testclusters.sh down '$(CLOUD)' fixture ;; *) echo "CLOUD is aws, azure or gcp" >&2; exit 2 ;; esac

# the cloud, phase and case of a ground-truth run, like make e2e-groundtruth CLOUD=aws PHASE=1 CASE='lb/eks-*'
# RELEASE=1 makes it release step 3a's run, strict, with the catalog checks, and failing on any skip, it needs GT_RELEASE too
CLOUD   ?= all
PHASE   ?=
CASE    ?=
RELEASE ?=

groundtruth-gate: ## Check every family has a ground-truth case or a dated waiver, and the oracle reads nothing of setdrift's tables (no cloud)
	go test -count=1 ./test/e2e/groundtruth/...
	test/e2e/groundtruth/run.sh --dry-run --cloud $(CLOUD) $(if $(PHASE),--phase $(PHASE)) $(if $(CASE),--case '$(CASE)')

e2e-groundtruth: ## Prove the exposure rules against what the clouds build, on the standing fixtures (bills, needs GT_OWNER_OK=1)
	test/e2e/groundtruth/run.sh --cloud $(CLOUD) $(if $(PHASE),--phase $(PHASE)) $(if $(CASE),--case '$(CASE)') $(if $(RELEASE),--release)

e2e-groundtruth-catalog: ## Check setdrift's instance types, permission actions and CLI flags against the clouds' catalogs (read-only, needs GT_OWNER_OK=1)
	test/e2e/groundtruth/catalog/catalog.sh --cloud $(CLOUD)

release-snapshot: ## Build the release archives and Homebrew formula into dist/ without publishing (needs goreleaser)
	goreleaser release --snapshot --clean

# removes bin/ and the tools in it
clean:
	rm -rf $(BIN)

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
