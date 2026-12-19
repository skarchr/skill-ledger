.PHONY: test build release clean

test:
	go test ./...

build:
	go build -o skle ./cmd/skle

release:
	./scripts/build-release.sh

clean:
	rm -rf dist skle coverage.out
