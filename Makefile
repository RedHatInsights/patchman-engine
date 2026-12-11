.DEFAULT_GOAL := help

ifneq ($(shell command -v podman-compose 2>/dev/null),)
COMPOSE_CMD ?= podman-compose
else
COMPOSE_CMD ?= docker compose
endif

dev_compose = $(COMPOSE_CMD) -f docker-compose.yml
test_compose = $(COMPOSE_CMD) -p patchman-engine-test -f docker-compose.test.yml
start_test_services = $(test_compose) up --build -d db kafka platform

.PHONY: help dev-up dev-down test test-down

help:
	@printf '%s\n' \
		'make dev-up    Build and start the dev stack' \
		'make dev-down  Stop and remove the dev containers' \
		'make test      Run the full test suite' \
		'make test-down Stop and remove the test services'

dev-up:
	$(dev_compose) up --build -d

dev-down:
	$(dev_compose) down

test:
	$(start_test_services)
	$(test_compose) run --rm --no-deps -T test

test-down:
	$(test_compose) down
