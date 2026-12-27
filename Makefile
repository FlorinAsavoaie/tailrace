BINARY := tailrace
ARCHS  := amd64 arm64

.PHONY: build
build: $(ARCHS:%=dist/$(BINARY)-linux-%)

# go build decides itself what is up to date.
.PHONY: FORCE
dist/$(BINARY)-linux-%: FORCE
	CGO_ENABLED=0 GOOS=linux GOARCH=$* go build -trimpath -ldflags='-s -w' -o $@ ./cmd/$(BINARY)

# Set MOTO_ENDPOINT to include the tests against a fake AWS.
.PHONY: test
test:
	go vet ./...
	go test -race ./...

.PHONY: clean
clean:
	rm -rf dist
