# Bundled Kubernetes minors: the ones in upstream support.
KUBE_TAGS ?= v1.34.0 v1.35.0 v1.36.0 v1.37.0
VERSION ?= 0.1.0-dev
LDFLAGS := -X piri.dev/piri/internal/version.Version=$(VERSION)

.PHONY: build install lsp install-lsp test vet fmt-check gen-types example check

build:
	go build -trimpath -ldflags "$(LDFLAGS)" -o bin/piri ./cmd/piri

# Install piri into $(go env GOBIN), or $(go env GOPATH)/bin when GOBIN is unset.
install:
	go install -trimpath -ldflags "$(LDFLAGS)" ./cmd/piri

# The language server is a separate binary (editors start it over stdio).
lsp:
	go build -trimpath -ldflags "$(LDFLAGS)" -o bin/piri-lsp ./cmd/piri-lsp

install-lsp:
	go install -trimpath -ldflags "$(LDFLAGS)" ./cmd/piri-lsp

test:
	go test ./...

vet:
	go vet ./...

fmt-check:
	@test -z "$$(gofmt -l .)" || (gofmt -l . && exit 1)
	go run ./cmd/piri fmt --check examples pkg/stdlib internal/cli/scaffold

# Regenerate the embedded Kubernetes type bundles, and the field docs that only
# the language server embeds, from the upstream OpenAPI v3 spec.
gen-types:
	rm -f pkg/k8s/kubedata/*.json.gz pkg/k8s/kubedocs/*.json.gz
	for t in $(KUBE_TAGS); do \
		m=$${t#v}; m=$${m%.*}; \
		go run ./internal/gen/k8stypes -tag $$t -out pkg/k8s/kubedata/$$m.json.gz \
			-docs-out pkg/k8s/kubedocs/$$m.json.gz || exit 1; \
	done

# Accept changes to the example package's golden render output.
update-golden:
	go test ./pkg/render -run TestExampleGolden -update

example: install
	piri lint examples/webapp
	piri render examples/webapp

check: fmt-check vet test
