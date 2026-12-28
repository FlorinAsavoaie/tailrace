BINARY := tailrace
ARCHS  := amd64 arm64

.PHONY: build
build: $(ARCHS:%=dist/$(BINARY)-linux-%)

# go build decides itself what is up to date.
.PHONY: FORCE
dist/$(BINARY)-linux-%: FORCE
	CGO_ENABLED=0 GOOS=linux GOARCH=$* go build -trimpath -ldflags='-s -w' -o $@ ./cmd/$(BINARY)

# Of the package. With a hyphen it is a prerelease, which RPM writes with a tilde.
VERSION ?= 0.0.0-dev

# For Amazon Linux 2023, both architectures. Needs Docker.
.PHONY: rpm
rpm: build
	docker build --file deploy/rpm/Dockerfile --build-arg RPM_VERSION='$(subst -,~,$(VERSION))' --output dist .

# Set MOTO_ENDPOINT to include the tests against a fake AWS.
.PHONY: test
test:
	go vet ./...
	go test -race ./...

.PHONY: clean
clean:
	rm -rf dist
