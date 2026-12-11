.DEFAULT_GOAL := help

ifneq ($(shell command -v podman-compose 2>/dev/null),)
COMPOSE_CMD ?= podman-compose
else
COMPOSE_CMD ?= docker compose
endif

dev_compose = $(COMPOSE_CMD) -f docker-compose.yml

.PHONY: help dev-up dev-down

help:
	@printf '%s\n' \
		'make dev-up    Build and start the dev stack' \
		'make dev-down  Stop and remove the dev containers'

dev-up:
	$(dev_compose) up --build -d

dev-down:
	$(dev_compose) down
