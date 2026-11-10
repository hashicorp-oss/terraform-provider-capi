TEST         ?= ./...
TESTARGS     ?=
TEST_COUNT   ?= 1
TEST_TIMEOUT ?= 10m

.PHONY: default
default: build

.PHONY: build
build:
	go install

# -race needs cgo, as in CI (.github/workflows/ci.yaml), so a data race is
# found here and not one round trip later.
.PHONY: test
test:
	CGO_ENABLED=1 go tool gotestsum --junitfile junit.xml -- -coverprofile=coverage.txt -covermode=atomic -race -count $(TEST_COUNT) -timeout $(TEST_TIMEOUT) $(TEST) $(TESTARGS)

# Against the management cluster KUBE_CONFIG_PATH names; without one the
# acceptance tests skip.
.PHONY: testacc
testacc:
	TF_ACC=1 go tool gotestsum --junitfile junit.xml -- -coverprofile=coverage.txt -covermode=atomic -count $(TEST_COUNT) -timeout $(TEST_TIMEOUT) $(TEST) $(TESTARGS)

.PHONY: lint
lint:
	golangci-lint run ./...

.PHONY: fmt
fmt:
	golangci-lint fmt ./...

.PHONY: generate
generate:
	go generate ./...
