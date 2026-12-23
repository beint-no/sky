.PHONY: build test vet install clean

PREFIX ?= $(HOME)/.local/bin

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o sky ./cmd/sky

test:
	go test -race -count=1 ./...

vet:
	go vet ./...

# Replace atomically by rename (macOS kills running binaries overwritten in place).
install: build
	mkdir -p $(PREFIX)
	cp sky $(PREFIX)/sky.new
	mv $(PREFIX)/sky.new $(PREFIX)/sky

clean:
	rm -f sky
	rm -rf dist
