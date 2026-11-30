# CostMap. Everything here runs offline, except "screens", which starts a headless Chrome against 127.0.0.1.

.PHONY: build test race check demo screens eu-prices

# -trimpath keeps the paths of the computer it is built on out of the binary.
build:
	go build -trimpath -o bin/costmap ./cmd/costmap

test:
	go test -count=1 ./...

race:
	go test -race -count=1 ./...

# What must be clean before a change is done: formatting, vet, the tests and the tests with the race detector.
check:
	@test -z "$$(gofmt -l .)" || { echo "gofmt needs to run on:"; gofmt -l .; exit 1; }
	go vet ./...
	go test -count=1 ./...
	go test -race -count=1 ./...

# The local page with two made-up accounts. No cloud account is contacted.
demo: build
	bin/costmap demo

# Takes screenshots of the page into web/devserver/screens from the dev server and its fixtures, and checks every
# page on the way (script errors, form controls without a name, cut amounts, sideways scrolling). Needs Node 22 or
# newer and Chrome or Chromium (set CHROME to its path when it is not in a usual place).
screens:
	node web/devserver/screens.mjs

# Refreshes internal/eucompare/index.json, the copy of MoveInfra's EU Cloud Price Index that "On EU clouds" and
# "costmap compare" use, from a local checkout of github.com/moveinfra/eu-cloud-prices (EU_PRICES). It reads that
# one file and contacts nobody; review the diff and run the tests after it.
EU_PRICES ?= ../eu-cloud-prices
eu-prices:
	go run internal/eucompare/gen.go -in $(EU_PRICES)/data/eu-cloud-prices.json -out internal/eucompare/index.json
