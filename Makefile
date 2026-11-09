.PHONY: up down status logs smoke smoke-recovery races persistence registry-smoke n8n-setup n8n-smoke test
up:
	python3 scripts/dev-env.py
	docker compose up --build -d --wait --wait-timeout 240
	python3 scripts/n8n-setup.py
down:
	docker compose down
status:
	docker compose ps
logs:
	docker compose logs --tail=100 api worker agent executor
smoke:
	python3 scripts/smoke.py
smoke-recovery:
	python3 scripts/smoke.py --recovery
races:
	python3 scripts/races.py --recovery
persistence:
	python3 scripts/persistence.py
registry-smoke:
	python3 scripts/registry-smoke.py
n8n-setup:
	python3 scripts/n8n-setup.py
n8n-smoke:
	python3 scripts/n8n-smoke.py
test:
	docker build --target test -f go/Dockerfile -t orchestrator-local-go-test .
	docker build --target test -f python/Dockerfile -t orchestrator-local-agent-test .
	docker build --target test -f rust/Dockerfile -t orchestrator-local-executor-test .
	docker build --target test -f deploy/discovery-fixtures/Dockerfile -t orchestrator-local-discovery-fixtures-test .
	docker build --target test -f deploy/n8n-a2a/Dockerfile -t orchestrator-local-n8n-a2a-test .
	python3 -X pycache_prefix=.local/pycache -m unittest discover -s scripts -p test_registry_cli.py
	python3 -X pycache_prefix=.local/pycache -m unittest discover -s scripts -p 'test_fintech*.py'
