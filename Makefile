.PHONY: up down run test integration generate smoke simulate seed
BASE ?= http://localhost:8080

up:        ## start Postgres and Redis
	docker compose up -d --wait
down:      ## stop them (data is kept)
	docker compose down
run: up    ## run the server; settings come from .env
	go run ./cmd/server
test:
	go vet ./...
	go test -race ./...
integration: ## race tests; starts its own Postgres and Redis in Docker
	go test -race -tags=integration ./tests/integration/...
generate:  ## regenerate Go code from db/queries
	sqlc generate
seed:      ## demo logins from the README; make seed BASE=...
	go run ./cmd/seed -base $(BASE)
simulate:  ## 300 orders and 100 riders; make simulate BASE=...
	go run ./cmd/simulator -base $(BASE)
smoke:     ## make smoke BASE=https://realtime-dispatch.onrender.com
	./scripts/smoke.sh $(BASE)
