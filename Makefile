GO ?= go
PREFIX ?= $(HOME)/.local
BINDIR ?= $(PREFIX)/bin
DATADIR ?= $(PREFIX)/share
BASH_COMP = $(DESTDIR)$(DATADIR)/bash-completion/completions/$(BIN)
ZSH_COMP = $(DESTDIR)$(DATADIR)/zsh/site-functions/_$(BIN)
FISH_COMP = $(DESTDIR)$(DATADIR)/fish/vendor_completions.d/$(BIN).fish
BIN := tmpfs-autopurge

.PHONY: build completions install uninstall test vet clean

build:
	CGO_ENABLED=0 $(GO) build -trimpath -o "build/$(BIN)" .

completions: build
	for shell in bash zsh fish; do \
		"build/$(BIN)" completion "$$shell" > "build/$(BIN).$$shell" || exit 1; \
	done

install: completions
	install -Dm644 "build/$(BIN).bash" "$(BASH_COMP)"
	install -Dm644 "build/$(BIN).zsh" "$(ZSH_COMP)"
	install -Dm644 "build/$(BIN).fish" "$(FISH_COMP)"
	install -Dm755 "build/$(BIN)" "$(DESTDIR)$(BINDIR)/$(BIN)"

uninstall:
	$(RM) "$(BASH_COMP)" "$(ZSH_COMP)" "$(FISH_COMP)"
	$(RM) "$(DESTDIR)$(BINDIR)/$(BIN)"

test:
	$(GO) test -race ./...

vet:
	$(GO) vet ./...

clean:
	$(RM) "build/$(BIN)" build/$(BIN).bash build/$(BIN).fish build/$(BIN).zsh
