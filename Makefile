include names.mk

VERSION ?= $(shell git describe --tags --match 'v*' --dirty 2>/dev/null | sed 's/^v//' || true)
ifeq ($(VERSION),)
VERSION := 0.0.0-dev
endif
ARCH    ?= $(shell uname -m)
GO      ?= go
GOFMT   ?= gofmt
CC      ?= gcc
BUILD   ?= .build
SOURCE_DATE_EPOCH ?= $(shell git log -1 --format=%ct 2>/dev/null || echo 0)
# Highest glibc symbol version libgate.so may need: it must load on
# the freedesktop 25.08 and 26.08 bases (and everything built on them).
GLIBC_MAX ?= 2.34

GOARCH_x86_64  := amd64
GOARCH_aarch64 := arm64
GOARCH := $(GOARCH_$(ARCH))

GEN_GO  := internal/names/names.go
GEN_PUB := gateconf/names.go
GEN_H   := $(BUILD)/gen/names.h
BIN     := $(BUILD)/payload/bin/$(NAME)
SO      := $(BUILD)/payload/lib/$(LIB)
FISH    := $(BUILD)/payload/share/fish/vendor_functions.d/fish_command_not_found.fish
VERFILE := $(BUILD)/payload/VERSION
TARBALL := $(BUILD)/dist/$(NAME)-$(VERSION)-$(ARCH).tar.gz

GO_SRC  := $(shell find cmd deploy internal gateconf -name '*.go' -not -name '*_test.go' 2>/dev/null) go.mod go.sum
C_SRC   := preload/preload.c preload/route.c preload/route.h
CFLAGS_ALL := -std=c11 -O2 -fPIC -Wall -Wextra -Werror -fvisibility=hidden \
	-D_FORTIFY_SOURCE=2 -I$(BUILD)/gen -Ipreload

.PHONY: all gen check-gen build payload test lint e2e clean FORCE

all: lint test build

gen: $(GEN_GO) $(GEN_PUB) $(GEN_H)

$(GEN_GO): names.mk scripts/gen-names.sh
	mkdir -p $(dir $@)
	NAME='$(NAME)' DIR_NAME='$(DIR_NAME)' MODULE='$(MODULE)' ENV_PREFIX='$(ENV_PREFIX)' LIB='$(LIB)' \
	COMPAT_NAME='$(COMPAT_NAME)' OLD_NAME='$(OLD_NAME)' OLD_ENV_PREFIX='$(OLD_ENV_PREFIX)' APPS_DIR='$(APPS_DIR)' \
	CACHE_CWD='$(CACHE_CWD)' CACHE_HOST='$(CACHE_HOST)' CACHE_NONE='$(CACHE_NONE)' HOST_PATH_CACHE='$(HOST_PATH_CACHE)' \
	CACHE_POLICY='$(CACHE_POLICY)' SHIM_DIR='$(SHIM_DIR)' AUTO_DIR='$(AUTO_DIR)' MODE_EXEC='$(MODE_EXEC)' \
	MODE_LOOKUP='$(MODE_LOOKUP)' MODE_POLICY='$(MODE_POLICY)' MODE_SHELL='$(MODE_SHELL)' MODE_SOCKET='$(MODE_SOCKET)' \
	MODE_AGENT='$(MODE_AGENT)' \
	./scripts/gen-names.sh go > $@.tmp && mv $@.tmp $@ && $(GOFMT) -w $@

$(GEN_PUB): names.mk scripts/gen-names.sh
	NAME='$(NAME)' DIR_NAME='$(DIR_NAME)' ENV_PREFIX='$(ENV_PREFIX)' COMPAT_NAME='$(COMPAT_NAME)' OLD_NAME='$(OLD_NAME)' \
	./scripts/gen-names.sh gateconf > $@.tmp && mv $@.tmp $@ && $(GOFMT) -w $@

$(GEN_H): names.mk scripts/gen-names.sh
	mkdir -p $(dir $@)
	NAME='$(NAME)' ENV_PREFIX='$(ENV_PREFIX)' LIB='$(LIB)' \
	CACHE_CWD='$(CACHE_CWD)' CACHE_HOST='$(CACHE_HOST)' CACHE_NONE='$(CACHE_NONE)' CACHE_POLICY='$(CACHE_POLICY)' \
	AUTO_DIR='$(AUTO_DIR)' MODE_EXEC='$(MODE_EXEC)' MODE_LOOKUP='$(MODE_LOOKUP)' MODE_POLICY='$(MODE_POLICY)' MODE_SHELL='$(MODE_SHELL)' \
	MODE_SOCKET='$(MODE_SOCKET)' \
	./scripts/gen-names.sh c > $@.tmp && mv $@.tmp $@

# Fails when names.mk and the committed Go files disagree (CI).
check-gen: $(GEN_H)
	@$(MAKE) -s -B $(GEN_GO) $(GEN_PUB) >/dev/null
	@git diff --quiet -- $(GEN_GO) $(GEN_PUB) || { echo "$(GEN_GO) or $(GEN_PUB) is stale: run make gen and commit"; exit 1; }

build: $(BIN) $(SO) $(FISH) $(VERFILE)

$(BIN): $(GO_SRC) $(GEN_GO) $(GEN_PUB) $(VERFILE)
	mkdir -p $(dir $@)
	CGO_ENABLED=0 GOOS=linux GOARCH=$(GOARCH) $(GO) build -trimpath -buildvcs=false \
		-ldflags '-s -w -X $(MODULE)/internal/names.Version=$(VERSION)' -o $@ ./cmd/$(NAME)

$(SO): $(C_SRC) $(GEN_H)
	mkdir -p $(dir $@)
	$(CC) $(CFLAGS_ALL) -shared -Wl,-z,relro,-z,now -Wl,--as-needed -o $@ \
		preload/preload.c preload/route.c

# fish's command-not-found hook: fish loads it from <payload>/share, which
# the preload library appends to XDG_DATA_DIRS (README, Shells).
$(FISH): runtime/fish_command_not_found.fish
	mkdir -p $(dir $@)
	cp $< $@
	chmod 644 $@

# The payload's version: the name of its directory below ROOT (deploy).
$(VERFILE): FORCE
	@mkdir -p $(dir $@)
	@echo '$(VERSION)' | cmp -s - $@ 2>/dev/null || echo '$(VERSION)' > $@

FORCE:

# The release tarball: bin/, lib/, share/, VERSION and LICENSE, what
# Parkland and rpak carry and deploy below ROOT/<version>/. Reproducible:
# sorted, fixed owner and mtime, gzip without a timestamp.
payload: $(TARBALL)

$(TARBALL): $(BIN) $(SO) $(FISH) $(VERFILE) LICENSE
	mkdir -p $(dir $@)
	cp LICENSE $(BUILD)/payload/LICENSE
	tar --sort=name --owner=0 --group=0 --numeric-owner --mtime=@$(SOURCE_DATE_EPOCH) \
		-C $(BUILD)/payload -cf - bin lib share VERSION LICENSE | gzip -n -9 > $@.tmp && mv $@.tmp $@
	@echo "$@: $$(sha256sum $@ | cut -d' ' -f1) $$(stat -c %s $@)"

test: $(GEN_H)
	$(GO) test ./...

lint: $(GEN_H) build
	$(GO) vet ./...
	@out="$$($(GOFMT) -l cmd deploy internal gateconf)"; \
	if [ -n "$$out" ]; then echo "gofmt -l reports:"; echo "$$out"; exit 1; fi
	./scripts/check-glibc.sh $(SO) $(GLIBC_MAX)
	@for f in $$(find . -path ./.git -prune -o -path ./.build -prune -o -path ./.pi-task -prune -o \
		-name '*.sh' -print) tests/e2e/fixtures/spawn-test; do \
		sh -n "$$f" || exit 1; done; echo "sh -n: ok"

# Builds the payload and two test apps without any gate in them
# (freedesktop 26.08, GNOME 51), installs them into a Flatpak user
# directory of the run's own, switches gate on for them with
# `gate enable` from the unpacked tarball, runs the matrix and
# removes everything it added.
e2e: payload
	TARBALL=$(TARBALL) ./tests/e2e/run.sh

clean:
	rm -rf $(BUILD)
