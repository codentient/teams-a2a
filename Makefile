.PHONY: test lint arch-lint image smoke
VERSION ?= dev

test:
	go vet ./...
	go test -race -count=1 ./...

lint:
	gofmt -l . | (! grep .)
	helm lint deploy/helm/teams-a2a-gateway -f deploy/helm/teams-a2a-gateway/ci/kagent-values.yaml
	shellcheck deploy/azure/*.sh deploy/teams-app/*.sh deploy/kind/*.sh

arch-lint:
	go run github.com/fe3dback/go-arch-lint@v1.19.3 check --project-path .

image:
	docker build --build-arg VERSION=$(VERSION) -t teams-a2a-gateway:$(VERSION) .

smoke:
	deploy/kind/smoke.sh
