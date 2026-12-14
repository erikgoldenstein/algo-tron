.DEFAULT_GOAL := help

BINARY ?= ./bin/algo-tron
SERVER_ARGS ?=
BOT_ARGS ?=
PYTHON ?= python3
COMMIT ?= $(shell git rev-parse --verify HEAD 2>/dev/null || printf dev)

.PHONY: help build run run-server dev run-bot stop-bots dry-run test check clean

help:
	@printf '%s\n' \
		'make build                         Build the Go server' \
		'make run                           Build and run the Go server' \
		'make dev                           Auto-restart server on source changes' \
		'make run-bot                       Run the default 64-bot swarm' \
		'make run-bot BOT_ARGS="--lobby mrmcd --prefix mrmcd-swarm --pid-file scripts/.tron-swarm-mrmcd.pid"' \
		'make stop-bots                     Stop the swarm' \
		'make dry-run BOT_ARGS="--seed 7"  Print bot profiles without connecting' \
		'make test                          Run Go tests' \
		'make check                         Run tests and Python syntax checks' \
		'' \
		'Pass server flags with SERVER_ARGS, bot flags with BOT_ARGS.'

build:
	@mkdir -p $(dir $(BINARY))
	go build -ldflags "-X main.buildCommit=$(COMMIT)" -o $(BINARY) ./cmd/algo-tron

run: build
	$(BINARY) $(SERVER_ARGS)

run-server: run

dev:
	$(PYTHON) scripts/dev.py -- $(SERVER_ARGS)

run-bot:
	$(PYTHON) scripts/bot_swarm.py $(BOT_ARGS)

stop-bots:
	$(PYTHON) scripts/bot_swarm.py --stop $(BOT_ARGS)

dry-run:
	$(PYTHON) scripts/bot_swarm.py --dry-run $(BOT_ARGS)

test:
	go test ./...

check: test
	go test -bench='Benchmark(TickFrame|InitMarshal|PushFanout|ComputePeriodEntries|ScoreboardCachedPageWarm|BotMove)$$' -benchtime=1x -run=^$$ ./cmd/algo-tron
	$(PYTHON) -m py_compile scripts/dev.py scripts/bot_swarm.py scripts/bot_swarm/*.py example_bots/*.py
	bash -n deploy.sh
	sh -n deploy/*.sh

clean:
	$(RM) $(BINARY)
