DATABASE_URL ?= postgres://sandypay:sandypay_local_only@127.0.0.1:55432/sandypay?sslmode=disable
TEST_DATABASE_URL ?= postgres://sandypay:sandypay_local_only@127.0.0.1:55432/sandypay_test?sslmode=disable
KAFKA_BROKERS ?= 127.0.0.1:19092
export DOCKER_CONTEXT ?= default

.PHONY: up down migrate seed serve relay reconcile notify test test-db test-integration demo

up:
	docker compose up -d --wait

down:
	docker compose down

migrate:
	DATABASE_URL='$(DATABASE_URL)' go run ./cmd/sandypay migrate

seed:
	DATABASE_URL='$(DATABASE_URL)' go run ./cmd/sandypay seed

serve:
	DATABASE_URL='$(DATABASE_URL)' KAFKA_BROKERS='$(KAFKA_BROKERS)' go run ./cmd/sandypay serve

relay:
	DATABASE_URL='$(DATABASE_URL)' KAFKA_BROKERS='$(KAFKA_BROKERS)' go run ./cmd/sandypay relay

reconcile:
	DATABASE_URL='$(DATABASE_URL)' go run ./cmd/sandypay reconcile

notify:
	DATABASE_URL='$(DATABASE_URL)' KAFKA_BROKERS='$(KAFKA_BROKERS)' go run ./cmd/sandypay notify

test:
	go test ./...

test-integration: test-db
	DATABASE_URL='$(TEST_DATABASE_URL)' go run ./cmd/sandypay migrate
	SANDYPAY_TEST_DATABASE_URL='$(TEST_DATABASE_URL)' go test ./internal/postgres -count=1
	SANDYPAY_TEST_DATABASE_URL='$(TEST_DATABASE_URL)' go test ./internal/httpapi -count=1
	SANDYPAY_TEST_DATABASE_URL='$(TEST_DATABASE_URL)' SANDYPAY_TEST_KAFKA_BROKERS='$(KAFKA_BROKERS)' go test ./internal/kafka -count=1

test-db:
	@docker compose exec -T postgres psql -U sandypay -d postgres -tc "SELECT 1 FROM pg_database WHERE datname='sandypay_test'" | grep -q 1 || \
		docker compose exec -T postgres psql -U sandypay -d postgres -c "CREATE DATABASE sandypay_test"

demo:
	bash scripts/demo.sh