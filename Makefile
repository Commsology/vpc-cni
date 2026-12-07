CONTAINER_ENGINE ?= podman
# Release images live in IBM Container Registry, tagged by version (docs/adr/0002).
# Set VERSION to the release (v1.2.3); the default marks a development build.
VERSION ?= dev
REGISTRY ?= de.icr.io/rovs
IMG ?= $(REGISTRY)/vpc-cni-lite:$(VERSION)
BFF_IMG ?= $(REGISTRY)/vpc-cni-lite-bff:$(VERSION)
PLUGIN_IMG ?= $(REGISTRY)/vpc-cni-lite-console-plugin:$(VERSION)
PLATFORM ?= linux/amd64

.PHONY: sitecheck build test test-unit test-cel test-integration test-cover \
	docker-build docker-push docker-build-bff docker-push-bff \
	docker-build-plugin docker-push-plugin docker-build-all docker-push-all \
	deploy generate fmt vet lint clean

build: fmt vet
	go build -o bin/manager ./cmd/manager

build-bff: fmt vet
	go build -o bin/bff ./cmd/bff

test: test-unit

test-unit:
	go test ./... -coverprofile cover.out -count=1

test-cel:
	KUBEBUILDER_ASSETS=$$(go run sigs.k8s.io/controller-runtime/tools/setup-envtest@release-0.19 use 1.34.1 -p path) go test ./api/... -run 'CEL|Policy' -v

test-integration:
	go test ./... -tags integration -coverprofile cover-integration.out -count=1 -timeout 10m

test-cover: test-unit
	go tool cover -func=cover.out

docker-build:
	$(CONTAINER_ENGINE) build --platform $(PLATFORM) -t $(IMG) .

docker-push:
	$(CONTAINER_ENGINE) push $(IMG)

docker-build-bff:
	$(CONTAINER_ENGINE) build --platform $(PLATFORM) -t $(BFF_IMG) -f cmd/bff/Dockerfile .

docker-push-bff:
	$(CONTAINER_ENGINE) push $(BFF_IMG)

docker-build-plugin:
	cd console-plugin && $(CONTAINER_ENGINE) build --platform $(PLATFORM) -t $(PLUGIN_IMG) .

docker-push-plugin:
	$(CONTAINER_ENGINE) push $(PLUGIN_IMG)

docker-build-all: docker-build docker-build-bff docker-build-plugin

docker-push-all: docker-push docker-push-bff docker-push-plugin

# Usage: make deploy HELM_VALUES=deploy/helm/rovs-vpc-cni-lite/values-<cluster>.yaml KUBE_CONTEXT=<context>
deploy:
	@test -n "$(HELM_VALUES)" || { echo "HELM_VALUES is required"; exit 1; }
	@test -n "$(KUBE_CONTEXT)" || { echo "KUBE_CONTEXT is required"; exit 1; }
	kubectl --context $(KUBE_CONTEXT) apply --server-side --force-conflicts -f deploy/helm/rovs-vpc-cni-lite/crds/
	helm --kube-context $(KUBE_CONTEXT) upgrade --install rovs-vpc-cni-lite deploy/helm/rovs-vpc-cni-lite/ \
		--namespace rovs-vpc-cni-lite --create-namespace \
		-f $(HELM_VALUES) --skip-crds

helm-lint:
	helm lint deploy/helm/rovs-vpc-cni-lite/

# Compare two rendered site overlays: make sitecheck A=prod=/tmp/prod.yaml B=dr=/tmp/dr.yaml
sitecheck:
	go run ./hack/sitecheck $(A) $(B)

helm-template:
	helm template test deploy/helm/rovs-vpc-cni-lite/ \
		--set clusterID=test --set vpc.region=us-south

generate:
	controller-gen object paths="./api/..."
	controller-gen crd paths="./api/..." output:crd:dir=deploy/helm/rovs-vpc-cni-lite/crds/

fmt:
	go fmt ./...

vet:
	go vet ./...

lint:
	golangci-lint run

clean:
	rm -rf bin/ cover.out cover-integration.out
