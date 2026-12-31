GO ?= go
PREFIX ?= $(HOME)/.local
BINDIR ?= $(PREFIX)/bin
BIN := tmpfs-autopurge

.PHONY: build install uninstall test vet clean

build:
	CGO_ENABLED=0 $(GO) build -trimpath -o "build/$(BIN)" .

install: build
	install -Dm755 "build/$(BIN)" "$(DESTDIR)$(BINDIR)/$(BIN)"

uninstall:
	$(RM) "$(DESTDIR)$(BINDIR)/$(BIN)"

test:
	$(GO) test -race ./...

vet:
	$(GO) vet ./...

clean:
	$(RM) "build/$(BIN)"
