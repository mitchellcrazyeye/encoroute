VERSION ?= dev

.PHONY: build test vet run docker-up docker-dev docker-down genkey

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o bin/encoroute ./cmd/encoroute

test:
	go test ./...

vet:
	go vet ./...

# Local run without Docker: plain HTTP on :8080, data in ./data
run:
	ENCOROUTE_DATA_DIR=./data ENCOROUTE_COOKIE_SECURE=false ENCOROUTE_LOG_FORMAT=text go run ./cmd/encoroute

docker-up:
	cd deploy && docker compose up -d --build

docker-dev:
	cd deploy && docker compose --profile dev up -d --build

docker-down:
	cd deploy && docker compose --profile dev down

genkey:
	go run ./cmd/encoroute genkey
