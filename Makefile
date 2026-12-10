.PHONY: build test lint vuln docker

build:
	CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o translink-stats .

test:
	go test -v ./...

lint:
	go vet ./...

vuln:
	govulncheck ./...

docker:
	docker build -t translink-stats:local .
