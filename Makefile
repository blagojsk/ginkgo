SHELL := /bin/bash

STATICCHECK := honnef.co/go/tools/cmd/staticcheck@v0.8.2
GOVULNCHECK := golang.org/x/vuln/cmd/govulncheck@v1.10.0

# A throwaway Postgres named and ported from this tree's path, so two trees never share one.
SLOT    := $(shell printf '%s' "$(CURDIR)" | cksum | awk '{print $$1 % 900}')
GATE_PG := ginkgo-gate-pg-$(SLOT)
GATE_PORT := $(shell echo $$((33000 + $(SLOT))))
GATE_DB := postgres://postgres:ginkgo@127.0.0.1:$(GATE_PORT)/ginkgo?sslmode=disable

# A long-lived Postgres for working on the code (make test, make bench, go run).
DEV_DB := postgres://postgres:ginkgo@localhost:55432/ginkgo?sslmode=disable

.PHONY: check quick heavy gofmt-check vet staticcheck columns ui-test build vulncheck test-race cover \
	test bench db db-stop provision deploy key admin logs

# Every gate: `mkdir -p logs && make check > logs/check.log 2>&1`, then read the exit code.
check: quick heavy

quick: gofmt-check vet staticcheck columns ui-test

gofmt-check:
	@out="$$(git ls-files -z '*.go' | xargs -0 $$(go env GOROOT)/bin/gofmt -l)"; \
	if [ -n "$$out" ]; then echo "gofmt would rewrite:"; echo "$$out"; exit 1; fi

vet:
	go vet ./...

staticcheck:
	go run $(STATICCHECK) ./...

columns:
	scripts/check-columns.sh

# The web UIs' tests (/admin and /app): Node's own test runner over a fake DOM, no packages.
ui-test:
	node --test test/ui/*.test.mjs

heavy: build vulncheck cover

build:
	go build ./...

vulncheck:
	go run $(GOVULNCHECK) ./...

# $(call gate,command) runs command against one tmpfs Postgres, removed with its volume.
define gate
	docker rm -fv $(GATE_PG) > /dev/null 2>&1 || true
	docker run -d --name $(GATE_PG) --tmpfs /var/lib/postgresql -e POSTGRES_PASSWORD=ginkgo \
		-e POSTGRES_DB=ginkgo -p 127.0.0.1:$(GATE_PORT):5432 postgres:18 > /dev/null
	trap 'docker rm -fv $(GATE_PG) > /dev/null' EXIT; \
	until docker exec $(GATE_PG) pg_isready -q -h 127.0.0.1 -U postgres; do sleep 0.3; done; \
	GINKGO_TEST_DATABASE_URL='$(GATE_DB)' $(1)
endef

test-race:
	$(call gate,go test -race -count=1 -p 1 ./...)

# test-race, measuring what every test covers in every package. Any block that no test ran fails it: the profile
# lists a block once per test binary, so a block counts as run if any copy of it was.
cover:
	mkdir -p logs
	$(call gate,go test -race -count=1 -p 1 -coverpkg=./... -coverprofile=logs/cover.out ./...)
	go tool cover -func=logs/cover.out | awk '/^total:/ {print "coverage: " $$3}'
	@scripts/check-cover.sh logs/cover.out

build-bin:
	go build -o bin/ginkgod ./cmd/ginkgod

test: db
	GINKGO_TEST_DATABASE_URL='$(DEV_DB)' go test -count=1 -p 1 -short ./...

bench: db
	GINKGO_TEST_DATABASE_URL='$(DEV_DB)' go test -count=1 -run TestLatency -v ./internal/api

db:
	@docker inspect ginkgo-pg >/dev/null 2>&1 || docker run -d --rm --name ginkgo-pg \
		-e POSTGRES_PASSWORD=ginkgo -e POSTGRES_DB=ginkgo -p 55432:5432 postgres:18 >/dev/null
	@until docker exec ginkgo-pg pg_isready -q -h 127.0.0.1 -U postgres; do sleep 0.3; done

db-stop:
	docker rm -fv ginkgo-pg

# --- host operations; DEPLOY_HOST is an SSH host alias ---------------------

provision:
	@test -n "$(DEPLOY_HOST)" && test -n "$(DOMAIN)" || \
		(echo "usage: make provision DEPLOY_HOST=host DOMAIN=memory.example.com"; exit 1)
	ssh $(DEPLOY_HOST) 'rm -rf /tmp/ginkgo-deploy && mkdir -p /tmp/ginkgo-deploy'
	scp -q deploy/* $(DEPLOY_HOST):/tmp/ginkgo-deploy/
	ssh $(DEPLOY_HOST) 'bash /tmp/ginkgo-deploy/provision.sh $(DOMAIN)'

deploy:
	DEPLOY_HOST=$(DEPLOY_HOST) VERSION=$(VERSION) deploy/deploy.sh

# make key DEPLOY_HOST=host OWNER=@ana NAME=laptop   (OWNER: @user, org or org/workspace)
key:
	@test -n "$(OWNER)" && test -n "$(NAME)" || \
		(echo "usage: make key DEPLOY_HOST=host OWNER=@user|org|org/workspace NAME=key-name"; exit 1)
	ssh $(DEPLOY_HOST) "sudo -u ginkgo bash -c 'set -a; . /etc/ginkgo/ginkgod.env; \
		/opt/ginkgo/ginkgod key create $(OWNER) $(NAME)'"

# Any other admin command on the host: make admin DEPLOY_HOST=host CMD="org create acme"
admin:
	ssh $(DEPLOY_HOST) "sudo -u ginkgo bash -c 'set -a; . /etc/ginkgo/ginkgod.env; /opt/ginkgo/ginkgod $(CMD)'"

logs:
	ssh $(DEPLOY_HOST) 'journalctl -u ginkgod -n 100 --no-pager'
