.DEFAULT_GOAL := help

export API PKG SERVICE TEST TOPIC

ifneq ($(shell command -v podman-compose 2>/dev/null),)
COMPOSE_CMD ?= podman-compose
else
COMPOSE_CMD ?= docker compose
endif

dev_compose = $(COMPOSE_CMD) -f compose.yaml -f compose.dev.yaml
worktree_project = $(shell basename "$$(pwd)" | tr '[:upper:]' '[:lower:]' | sed 's/[^a-z0-9_-]//g; s/^[^a-z0-9]*//')
test_project = $(or $(COMPOSE_PROJECT_NAME),$(worktree_project),patchman-engine)-test
test_compose = COMPOSE_PROFILES= $(COMPOSE_CMD) -p "$(test_project)" -f compose.yaml -f compose.test.yaml
prod_compose = $(COMPOSE_CMD) -f compose.yaml -f compose.prod.yaml
start_test_services = $(test_compose) up --build -d db kafka platform

.PHONY: compose-check
.PHONY: help dev-up dev-down dev-stop dev-psql dev-admin test test-down test-psql test-one
.PHONY: kafka-shell kafka-topics kafka-consume kafka-produce

help:
	@printf '%s\n' \
		'make compose-check Validate the dev, test, and prod configurations' \
		'make dev-up    Build and start the dev stack' \
		'make dev-down  Stop and remove the dev containers' \
		'make dev-stop  Stop one dev service (SERVICE=evaluator_upload)' \
		'make dev-psql  Open a database shell in the dev stack' \
		'make dev-admin Call the dev Admin API (API=/admin/sync)' \
		'make test      Run the full test suite' \
		'make test-down Stop and remove the test services' \
		'make test-psql Open a database shell in the test stack' \
		'make test-one  Run one test (PKG=./package TEST=TestName)' \
		'make kafka-shell   Open a shell in the dev Kafka service' \
		'make kafka-topics  List dev Kafka topics' \
		'make kafka-consume Read a topic from the beginning (TOPIC required)' \
		'make kafka-produce Send records from stdin (TOPIC required)'

compose-check:
	$(dev_compose) config --quiet
	$(test_compose) config --quiet
	$(prod_compose) config --quiet

dev-up:
	$(dev_compose) up --build -d

dev-down:
	$(dev_compose) down

dev-stop:
	$(dev_compose) stop -- "$${SERVICE:?SERVICE is required}"

dev-psql:
	$(dev_compose) exec db sh -c 'exec psql -U "$$POSTGRES_USER" -d "$$POSTGRES_DB"'

dev-admin:
	$(dev_compose) exec -T admin curl -fsS "http://localhost:8080/api/patch$${API:?API is required}"

test:
	$(start_test_services)
	$(test_compose) run --rm --no-deps -T test

test-down:
	$(test_compose) down

test-psql:
	$(test_compose) exec db sh -c 'exec psql -U "$$POSTGRES_USER" -d "$$POSTGRES_DB"'

test-one:
	@: "$${PKG:?Set PKG=./package}" "$${TEST:?Set TEST=TestName}"
	$(start_test_services)
	$(test_compose) run --rm --no-deps -T test ./scripts/go_test_db.sh "$$PKG" "$$TEST"

kafka-shell:
	$(dev_compose) exec kafka bash

kafka-topics:
	$(dev_compose) exec -T kafka /opt/kafka/bin/kafka-topics.sh --bootstrap-server kafka:9092 --list

kafka-consume:
	$(dev_compose) exec -T kafka /opt/kafka/bin/kafka-console-consumer.sh --bootstrap-server kafka:9092 \
		--topic="$${TOPIC:?TOPIC is required}" --from-beginning

kafka-produce:
	$(dev_compose) exec -T kafka /opt/kafka/bin/kafka-console-producer.sh --bootstrap-server kafka:9092 \
		--topic="$${TOPIC:?TOPIC is required}"
