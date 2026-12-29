.PHONY: run install

run:
	docker compose up --build -d --wait

install:
	go install -mod=readonly ./cmd/items
