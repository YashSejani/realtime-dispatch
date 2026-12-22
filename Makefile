.PHONY: up down run test integration generate smoke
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
smoke:     ## make smoke BASE=https://realtime-dispatch.onrender.com
	./scripts/smoke.sh $(BASE)
