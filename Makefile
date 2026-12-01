TEST_DB := postgres://postgres:ginkgo@localhost:55432/ginkgo?sslmode=disable

.PHONY: build test bench db db-stop provision deploy key admin logs

build:
	go build -o bin/ginkgod ./cmd/ginkgod

# Integration tests against a throwaway Postgres 18 in Docker.
test: db
	GINKGO_TEST_DATABASE_URL='$(TEST_DB)' go test -count=1 -p 1 -short ./...

bench: db
	GINKGO_TEST_DATABASE_URL='$(TEST_DB)' go test -count=1 -run TestLatency -v ./internal/api

db:
	@docker inspect ginkgo-pg >/dev/null 2>&1 || docker run -d --rm --name ginkgo-pg \
		-e POSTGRES_PASSWORD=ginkgo -e POSTGRES_DB=ginkgo -p 55432:5432 postgres:18 >/dev/null
	@until docker exec ginkgo-pg pg_isready -q -U postgres; do sleep 0.3; done

db-stop:
	docker rm -f ginkgo-pg

# --- host operations; DEPLOY_HOST is an SSH host alias ---------------------

provision:
	@test -n "$(DEPLOY_HOST)" && test -n "$(DOMAIN)" || (echo "usage: make provision DEPLOY_HOST=host DOMAIN=memory.example.com"; exit 1)
	ssh $(DEPLOY_HOST) 'rm -rf /tmp/ginkgo-deploy && mkdir -p /tmp/ginkgo-deploy'
	scp -q deploy/* $(DEPLOY_HOST):/tmp/ginkgo-deploy/
	ssh $(DEPLOY_HOST) 'bash /tmp/ginkgo-deploy/provision.sh $(DOMAIN)'

deploy:
	DEPLOY_HOST=$(DEPLOY_HOST) deploy/deploy.sh

# make key DEPLOY_HOST=host OWNER=@ana NAME=laptop   (OWNER: @user, org or org/workspace)
key:
	@test -n "$(OWNER)" && test -n "$(NAME)" || (echo "usage: make key DEPLOY_HOST=host OWNER=@user|org|org/workspace NAME=key-name"; exit 1)
	ssh $(DEPLOY_HOST) "sudo -u ginkgo bash -c 'set -a; . /etc/ginkgo/ginkgod.env; /opt/ginkgo/ginkgod key create $(OWNER) $(NAME)'"

# Any other admin command on the host: make admin DEPLOY_HOST=host CMD="org create acme"
admin:
	ssh $(DEPLOY_HOST) "sudo -u ginkgo bash -c 'set -a; . /etc/ginkgo/ginkgod.env; /opt/ginkgo/ginkgod $(CMD)'"

logs:
	ssh $(DEPLOY_HOST) 'journalctl -u ginkgod -n 100 --no-pager'
