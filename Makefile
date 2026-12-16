BROWSER ?= xdg-open

.PHONY: bank-simulator swagger test test-unit test-integration

bank-simulator:
	podman compose up

swagger:
	@url=http://localhost:8090/swagger/index.html; \
	swagger_ready() { curl --noproxy '*' --fail --silent --max-time 1 --output /dev/null "$$url"; }; \
	open_swagger() { $(BROWSER) "$$url" || printf 'Open Swagger UI at %s\n' "$$url"; }; \
	if swagger_ready; then open_swagger; exit; fi; \
	( \
		for attempt in $$(seq 60); do \
			if swagger_ready; then open_swagger; exit; fi; \
			sleep 1; \
		done; \
		printf 'Swagger UI did not respond at %s\n' "$$url" >&2; \
	) & \
	browser_pid=$$!; \
	trap 'kill "$$browser_pid" 2>/dev/null || true' EXIT; \
	go run .

test: test-unit test-integration

test-unit:
	go test -count=1 ./...

test-integration:
	go test -count=1 -tags=integration ./integration
