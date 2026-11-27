KUBE_TAG ?= v1.31.0
KUBE_MINOR ?= 1.31
VERSION ?= 0.1.0-dev
LDFLAGS := -X piri.dev/piri/internal/version.Version=$(VERSION)

.PHONY: build test vet fmt-check gen-types example check

build:
	go build -trimpath -ldflags "$(LDFLAGS)" -o bin/piri ./cmd/piri

test:
	go test ./...

vet:
	go vet ./...

fmt-check:
	@test -z "$$(gofmt -l .)" || (gofmt -l . && exit 1)
	go run ./cmd/piri fmt --check examples pkg/stdlib internal/cli/scaffold

# Regenerate the embedded Kubernetes type bundle from the upstream OpenAPI v3 spec.
gen-types:
	go run ./internal/gen/k8stypes -tag $(KUBE_TAG) -out pkg/k8s/kubedata/$(KUBE_MINOR).json.gz

# Accept changes to the example package's golden render output.
update-golden:
	go test ./pkg/render -run TestExampleGolden -update

example: build
	bin/piri lint examples/webapp
	bin/piri render examples/webapp

check: fmt-check vet test
