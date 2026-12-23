.PHONY: build test demo check-clients

build:
	go build -o bin/ ./cmd/...

# With a Redis on localhost the limits are tested on that too.
test:
	go vet ./...
	go test -race -parallel 64 ./...

# Without Docker: fake providers, clients that keep the gateway busy, and the
# gateway itself. Open http://localhost:8080/console/#admin=demo&key=baton-demo-search
demo: build
	bin/fakellm -gateway http://localhost:8080 -keys baton-demo-search,baton-demo-support -length 120 & \
	trap "kill $$!" EXIT; \
	REDIS_URL=$(REDIS_URL) FAKELLM=http://localhost:9000 bin/baton -config examples/demo.yaml

# Needs a running demo, and: pip install openai anthropic
check-clients:
	python3 tools/check_clients.py
