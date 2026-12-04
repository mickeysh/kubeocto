IMG ?= ghcr.io/kubeocto/kubeocto:v0.2.3
PLATFORM ?= linux/amd64

.PHONY: test tidy sync-crds helm-lint docker-build docker-push install-crds deploy

tidy:
	docker run --rm -v "$(PWD):/workspace" -w /workspace golang:1.24 go mod tidy

test:
	docker run --rm -v "$(PWD):/workspace" -w /workspace golang:1.24 go test -v ./...

sync-crds:
	cp config/crd/*.yaml charts/kubeocto/crds/

helm-lint: sync-crds
	helm lint charts/kubeocto
	helm template kubeocto charts/kubeocto -n kubeocto-system > /dev/null

docker-build:
	docker build --platform $(PLATFORM) -t $(IMG) .

docker-push: docker-build
	docker push $(IMG)

install-crds:
	kubectl apply -f config/crd/

deploy:
	kubectl apply -k config/
