.PHONY: run install pg md all

run_selectors := $(sort $(filter pg md all,$(MAKECMDGOALS)))
ifneq ($(run_selectors),)
ifneq ($(words $(run_selectors)),1)
$(error Choose only one selector for 'make run': pg, md, or all)
endif
ifeq ($(filter run,$(MAKECMDGOALS)),)
$(error Use 'make run $(run_selectors)' to select services)
endif
endif

run_services_pg := items-postgres grafana
run_services_md := items-mongodb grafana

run:
	@if [ -z "$$DOCKER_SOCKET_PATH" ]; then \
		if [ -n "$$DOCKER_CONTEXT" ] || [ -z "$$DOCKER_HOST" ]; then \
			endpoint=$$(docker context inspect $${DOCKER_CONTEXT:+"$$DOCKER_CONTEXT"} --format '{{.Endpoints.docker.Host}}' 2>/dev/null) || endpoint=; \
		else \
			endpoint=$$DOCKER_HOST; \
		fi; \
		case "$$endpoint" in \
			unix:///*) export DOCKER_SOCKET_PATH="$${endpoint#unix://}" ;; \
		esac; \
	fi; \
	$(strip docker compose up --build -d --wait $(run_services_$(run_selectors)))

pg md all: ;

install:
	go install -mod=readonly ./cmd/items
