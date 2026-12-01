ROOT    := $(abspath ../..)
NO      ?= $(ROOT)/bin/no
SQLITE  ?= /usr/bin/sqlite3

.PHONY: test-nosql vet fixture-check

test-nosql:
	cd $(ROOT) && $(NO) build --check example/nosql/lib.no
	cd $(ROOT) && $(NO) vet example/nosql
	cd $(ROOT) && $(NO) test -timeout 120 example/nosql/tests
	$(MAKE) fixture-check SQLITE="$(SQLITE)"

vet:
	cd $(ROOT) && $(NO) vet example/nosql

fixture-check:
	@version="$$($(SQLITE) --version)"; \
	case "$$version" in \
		3.54.0\ *) ;; \
		*) echo "fixture-check requires canonical SQLite 3.54.0, got: $$version" >&2; exit 1 ;; \
	esac
	@mkdir -p ../../tmp/nosql-fixtures
	$(SQLITE) :memory: '.read tests/fixtures/stage1.sql' > ../../tmp/nosql-fixtures/stage1.actual
	diff -u tests/fixtures/stage1.expected ../../tmp/nosql-fixtures/stage1.actual
	$(SQLITE) :memory: '.read tests/fixtures/stage3.sql' > ../../tmp/nosql-fixtures/stage3.actual
	diff -u tests/fixtures/stage3.expected ../../tmp/nosql-fixtures/stage3.actual
	@echo "CANONICAL STAGE 1 AND STAGE 3 FIXTURES PASSED"
