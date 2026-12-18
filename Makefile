# 캠퍼스 이동수단 공유 시스템 — 개발 명령
# Go 1.27.5 는 go.mod 의 toolchain 줄을 보고 자동으로 받는다.

DB_URL ?= postgres://campus:campus-dev-only@127.0.0.1:55432/campus?sslmode=disable
export TEST_DATABASE_URL ?= $(DB_URL)
BIN := bin/campusmobility
# 화면 시험(make e2e)은 매번 새로 만드는 별도 DB를 쓴다. 개발 DB(campus)는 건드리지 않는다.
# 화면 시험 DB와 포트. 여러 복사본에서 동시에 돌릴 때 make e2e E2E_DB=... E2E_PORT=... E2E_ADMIN_PORT=... 로 바꾼다
E2E_DB ?= campus_e2e
E2E_PORT ?= 18080
E2E_ADMIN_PORT ?= 18081
E2E_DB_URL ?= postgres://campus:campus-dev-only@127.0.0.1:55432/$(E2E_DB)?sslmode=disable

.PHONY: help gen gen-db gen-api web build release run phone db-up db-down test test-go test-web e2e qr-sheet cover lint typecheck arch arch-canary secrets secrets-canary

help:
	@echo "make run       화면을 빌드하고 DB를 띄운 뒤 실행 파일 하나로 시작 (http://127.0.0.1:8080, 관리자 http://127.0.0.1:8081)"
	@echo "make test      Go 테스트(테스트용 DB 포함) + 화면 테스트"
	@echo "make e2e       브라우저 화면 시험 (Playwright, 휴대폰 크기 Chrome): 빌드 후 빈 DB(campus_e2e)로 서버를 127.0.0.1:18080 에 띄워 확인"
	@echo "make release 서버에 올릴 묶음 (release/campusmobility-버전-linux-amd64.tar.gz). 풀어서 sudo ./install.sh (deploy/README.md)"
	@echo "make phone     실제 휴대폰으로 시험: make run 으로 서버를 켠 뒤 다른 창에서 실행. 같은 와이파이의 휴대폰에 https 주소를 연다"
	@echo "make qr-sheet  휴대폰으로 찍어 볼 개발용 자전거 10대의 QR 모음을 web/qr-sheet/index.html 로 만들기"
	@echo "make cover     커버리지 (자동 생성 코드 제외)"
	@echo "make gen       api/openapi.yaml, db/ 에서 코드 다시 생성"
	@echo "make arch      의존 규칙 R1~R5 검사 (go-arch-lint, .go-arch-lint.yml)"
	@echo "make arch-canary     대여 → 정산을 일부러 금지해 검사가 위반을 잡는지 확인 (잡으면 통과)"
	@echo "make secrets   비밀값 유출 검사 (gitleaks, .gitleaks.toml)"
	@echo "make secrets-canary  가짜 AWS 키 파일로 비밀값 검사가 잡는지 확인 (잡으면 통과)"

gen: gen-db gen-api

gen-db:
	sqlc generate

gen-api:
	go tool oapi-codegen -config api/oapi-codegen.yaml api/openapi.yaml
	go tool oapi-codegen -config api/oapi-codegen-admin.yaml api/admin.yaml
	cd web && npm run gen:api

web:
	cd web && npm ci && npm run build

build: web
	go build -o $(BIN) ./cmd/server

# 서버에 올릴 묶음: 리눅스용 실행 파일(화면 포함), 설치 스크립트, 기본 설정 파일 (deploy/README.md)
RELEASE_ARCH ?= amd64
VERSION := $(shell date +%Y%m%d-%H%M%S)
RELEASE_DIR := release/campusmobility-$(VERSION)
release: web
	rm -rf $(RELEASE_DIR) && mkdir -p $(RELEASE_DIR)/config
	CGO_ENABLED=0 GOOS=linux GOARCH=$(RELEASE_ARCH) go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o $(RELEASE_DIR)/campusmobility ./cmd/server
	cp deploy/install.sh deploy/backup.sh deploy/campusmobility.service deploy/campusmobility-guard.service deploy/campusmobility-guard.timer deploy/campusmobility-basebackup.service deploy/campusmobility-basebackup.timer deploy/server.conf.example deploy/README.md $(RELEASE_DIR)/
	cp config/fee-rules.json config/holidays.json config/legal-documents.json $(RELEASE_DIR)/config/
	echo $(RELEASE_ARCH) > $(RELEASE_DIR)/ARCH
	COPYFILE_DISABLE=1 tar --no-xattrs -C release -czf release/campusmobility-$(VERSION)-linux-$(RELEASE_ARCH).tar.gz campusmobility-$(VERSION)
	@echo "묶음: release/campusmobility-$(VERSION)-linux-$(RELEASE_ARCH).tar.gz"

db-up:
	docker compose up -d --wait db

db-down:
	docker compose down

run: build db-up
	DATABASE_URL='$(DB_URL)' ./$(BIN)

# 실제 휴대폰으로 시험할 때만 켠다. 휴대폰 브라우저는 https 에서만 카메라(QR)와 위치를 쓰게 해 준다.
# 개발 서버(127.0.0.1:8080)를 이 컴퓨터의 와이파이 주소에 https 로 열어 준다. 관리자 화면은 열지 않는다.
phone:
	go run ./cmd/phoneproxy

test: test-go test-web

test-go: db-up
	go test -race -count=1 ./...

test-web:
	cd web && npm test

# 브라우저 화면 시험. 화면과 실행 파일을 빌드하고, 시험 DB를 지우고 새로 만든 뒤
# Playwright 가 실행 파일을 모의 연동으로 띄워 시험한다 (web/playwright.config.ts).
# 결과: web/playwright-report/ (HTML 보고서), web/test-results/ (실패 기록·주요 화면 캡처)
e2e: db-up
	cd web && npm run build
	go build -o $(BIN) ./cmd/server
	docker compose exec -T db psql -U campus -d campus -v ON_ERROR_STOP=1 \
		-c 'DROP DATABASE IF EXISTS $(E2E_DB) WITH (FORCE)' -c 'CREATE DATABASE $(E2E_DB)'
	cd web && E2E_DATABASE_URL='$(E2E_DB_URL)' E2E_PORT=$(E2E_PORT) E2E_ADMIN_PORT=$(E2E_ADMIN_PORT) npx playwright test

# 휴대폰 카메라로 시험할 때 화면에 띄우거나 인쇄해서 찍는다. QR에는 자전거 번호만 들어 있다.
qr-sheet:
	cd web && node scripts/qr-sheet.mjs

cover: db-up
	go test -count=1 -coverpkg=./internal/... -coverprofile=coverage.out ./...
	grep -v -e '\.gen\.go' -e 'internal/testkit' coverage.out > coverage.nogen.out
	go tool cover -func=coverage.nogen.out | tail -1
	cd web && npm run coverage

lint:
	go vet ./...
	cd web && npm run lint

typecheck:
	go build ./...
	cd web && npm run typecheck

# ── 아키텍처 준수 검사 (implementation-plan.md 4장, architecture.md 5.3 R1~R5) ──
# 검사는 보고만 한다. 위반이 있어도 완료 판정을 막지 않고, 처리는 사용자가 정한다 (4장).

arch:
	go tool go-arch-lint check --output-color=false

# 카나리아: .go-arch-lint.yml 에서 표시가 붙은 한 줄(대여 → 정산 허용)만 지운 사본으로 검사한다.
# 실제로 있는 의존을 금지했으므로 검사가 실패해야 하고, 그 실패가 대여 → 정산 위반 때문일 때만 통과한다.
ARCH_CANARY_MARK := canary:rental->billing

arch-canary:
	@set -u; \
	cfg=$$(mktemp -t arch-canary.XXXXXX); out=$$(mktemp -t arch-canary-out.XXXXXX); \
	trap 'rm -f "$$cfg" "$$out"' EXIT; \
	n=$$(grep -c '$(ARCH_CANARY_MARK)' .go-arch-lint.yml); \
	if [ "$$n" != 1 ]; then echo "arch-canary 실패: .go-arch-lint.yml 에 '$(ARCH_CANARY_MARK)' 표시 줄이 정확히 하나 있어야 합니다 (지금 $$n)"; exit 1; fi; \
	grep -v '$(ARCH_CANARY_MARK)' .go-arch-lint.yml > "$$cfg"; \
	echo "arch-canary: 대여 → 정산 import 를 금지한 설정으로 검사합니다 (실패해야 정상)"; \
	if go tool go-arch-lint check --output-color=false --arch-file "$$cfg" > "$$out" 2>&1; then \
		cat "$$out"; echo "arch-canary 실패: 금지한 의존이 있는데 검사가 통과했습니다"; exit 1; \
	fi; \
	hits=$$(grep -c "Component rental shouldn't depend on campusmobility/internal/domain/billing" "$$out"); \
	if [ "$$hits" -eq 0 ]; then \
		cat "$$out"; echo "arch-canary 실패: 검사는 실패했지만 대여 → 정산 위반 때문이 아닙니다"; exit 1; \
	fi; \
	grep "shouldn't depend on" "$$out"; \
	echo "arch-canary 통과: 대여 → 정산 위반 $$hits 건을 잡았습니다"

# ── 비밀값 유출 검사 (implementation-plan.md 2장 1단계) ──
# gitleaks 는 go.mod 에 넣지 않고 따로 설치한다: brew install gitleaks
GITLEAKS ?= gitleaks

secrets:
	@command -v $(GITLEAKS) >/dev/null || { echo "gitleaks 가 없습니다. 설치: brew install gitleaks"; exit 1; }
	$(GITLEAKS) dir . --config .gitleaks.toml --no-banner --redact --verbose

# 카나리아: 저장소 밖 임시 파일에 매번 새로 만든 가짜 AWS 키를 두고 같은 설정으로 검사한다.
# (AWS 문서의 예시 키 AKIAIOSFODNN7EXAMPLE 은 gitleaks 기본 규칙이 일부러 봐주므로 쓰지 않는다.)
secrets-canary:
	@command -v $(GITLEAKS) >/dev/null || { echo "gitleaks 가 없습니다. 설치: brew install gitleaks"; exit 1; }
	@set -u; \
	leak=$$(mktemp -t secrets-canary.XXXXXX); report=$$(mktemp -t secrets-canary-report.XXXXXX); \
	trap 'rm -f "$$leak" "$$report"' EXIT; \
	printf 'AWS_ACCESS_KEY_ID = "AKIA%s"\n' "$$(LC_ALL=C tr -dc 'A-Z2-7' </dev/urandom | head -c 16)" > "$$leak"; \
	echo "secrets-canary: 가짜 AWS 키 파일을 검사합니다 (찾아야 정상)"; \
	if $(GITLEAKS) dir "$$leak" --config .gitleaks.toml --no-banner --redact \
		--report-format json --report-path "$$report" >/dev/null 2>&1; then \
		echo "secrets-canary 실패: 가짜 키를 찾지 못했습니다"; exit 1; \
	fi; \
	if ! grep -q '"RuleID": "aws-access-token"' "$$report"; then \
		cat "$$report"; echo "secrets-canary 실패: 검사는 실패했지만 aws-access-token 규칙 때문이 아닙니다"; exit 1; \
	fi; \
	echo "secrets-canary 통과: 가짜 AWS 키를 aws-access-token 규칙으로 찾았습니다"
