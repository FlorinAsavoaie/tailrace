BINARY := tailrace
ARCHS  := amd64 arm64

.PHONY: build
build: $(ARCHS:%=dist/$(BINARY)-linux-%)

# go build decides itself what is up to date.
.PHONY: FORCE
dist/$(BINARY)-linux-%: FORCE
	CGO_ENABLED=0 GOOS=linux GOARCH=$* go build -trimpath -ldflags='-s -w' -o $@ ./cmd/$(BINARY)

.PHONY: test
test:
	go vet ./...
	go test -race ./...

.PHONY: clean
clean:
	rm -rf dist
