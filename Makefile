# amd-collector (amdgpu_exporter): build, test, install and package.
#
# Distro packaging (packaging/rpm, packaging/debian, packaging/arch) calls
# `make build`, `make test` and `make install`, so build flags live here only.

NAME     := amdgpu_exporter
# Repository name: GitHub's /archive/vX.Y.Z.tar.gz unpacks to $(SRCNAME)-X.Y.Z/.
SRCNAME  := amd-collector
VERSION  ?= 0.3.0
GO       ?= go

PREFIX   ?= /usr/local
BINDIR   ?= $(PREFIX)/bin
MANDIR   ?= $(PREFIX)/share/man
UNITDIR  ?= $(PREFIX)/lib/systemd/system
# Where the unit reads AMDGPU_EXPORTER_ARGS from. Distros override this:
# Debian /etc/default, Fedora /etc/sysconfig, Arch /etc/conf.d.
ENVFILE  ?= /etc/default/$(NAME)
DESTDIR  ?=

# Static, reproducible, position-independent binary; no cgo. -buildvcs=false:
# distro builds run inside other git checkouts (or none); the version comes
# from -X main.version, not from git.
# Not named LDFLAGS/GOFLAGS: dpkg, makepkg and rpmbuild export LDFLAGS with C
# linker options (-Wl,...) that Go's linker rejects, and GOFLAGS is read by go.
export CGO_ENABLED := 0
GO_BUILDFLAGS ?= -trimpath -buildmode=pie -buildvcs=false
GO_LDFLAGS    ?= -s -w -X main.version=$(VERSION)

SRC := go.mod Makefile LICENSE README.md REVIEW.md SECURITY.md CONTRIBUTING.md \
	.gitignore cmd grafana internal man packaging scripts

.PHONY: all build test vet check-man check-version fuzz install uninstall dist deb rpm arch clean

all: build

build:
	$(GO) build $(GO_BUILDFLAGS) -ldflags '$(GO_LDFLAGS)' -o bin/$(NAME) ./cmd/$(NAME)

test:
	$(GO) test -count=1 ./...

vet: check-man
	$(GO) vet ./...
	@test -z "$$(gofmt -l .)" || { gofmt -l .; echo "gofmt needed"; exit 1; }

# groff -ww prints every warning; any output fails the check.
check-man:
	@out=$$(groff -man -ww -z man/$(NAME).1 2>&1); \
		test -z "$$out" || { echo "$$out"; exit 1; }

# Every file that carries the version must agree (CI and release run this).
check-version:
	scripts/check-version.sh $(VERSION)

# Each fuzzer for FUZZTIME (default 30s). Not part of `test`: it is slow.
FUZZTIME ?= 30s
fuzz:
	@for f in FuzzDecodeGPUMetrics FuzzParseDPM FuzzParseFdinfo FuzzParsePowerProfiles FuzzParseSize; do \
		$(GO) test -run '^$$' -fuzz="^$$f$$" -fuzztime=$(FUZZTIME) ./internal/amdgpu || exit 1; done
	$(GO) test -run '^$$' -fuzz='^FuzzLabelValue$$' -fuzztime=$(FUZZTIME) ./internal/expo

# The unit is generated on every install (not a file target) so its paths
# always match this install's BINDIR and ENVFILE. The man page is installed
# uncompressed; dh_compress, makepkg and rpmbuild compress it themselves.
# An existing ENVFILE is kept: overwriting it would undo local settings such
# as a restricted listen address.
install:
	@mkdir -p bin
	sed -e 's|@BINDIR@|$(BINDIR)|g' -e 's|@ENVFILE@|$(ENVFILE)|g' \
		packaging/systemd/$(NAME).service.in > bin/$(NAME).service
	install -Dm755 bin/$(NAME) $(DESTDIR)$(BINDIR)/$(NAME)
	install -Dm644 bin/$(NAME).service $(DESTDIR)$(UNITDIR)/$(NAME).service
	install -Dm644 man/$(NAME).1 $(DESTDIR)$(MANDIR)/man1/$(NAME).1
	@if [ -e "$(DESTDIR)$(ENVFILE)" ]; then \
		echo "keeping existing $(DESTDIR)$(ENVFILE)"; \
	else \
		install -Dm644 packaging/$(NAME).env "$(DESTDIR)$(ENVFILE)"; \
	fi

# Leaves ENVFILE alone: it may hold local settings.
uninstall:
	rm -f $(DESTDIR)$(BINDIR)/$(NAME) $(DESTDIR)$(UNITDIR)/$(NAME).service \
		$(DESTDIR)$(MANDIR)/man1/$(NAME).1

# Source tarball laid out like GitHub's /archive/vX.Y.Z.tar.gz, so the
# RPM spec and PKGBUILD accept either one. Fixed owner, mtime and order make
# it reproducible.
dist:
	@mkdir -p dist
	tar --transform 's,^,$(SRCNAME)-$(VERSION)/,' --owner=0 --group=0 \
		--sort=name --mtime='2026-01-01 00:00Z' \
		-czf dist/$(SRCNAME)-$(VERSION).tar.gz $(SRC)

# Binary .deb, built with dpkg-buildpackage from the dist tarball.
# DEB_FLAGS=-d skips the Build-Depends check, for building with a newer Go
# than the distro's golang-go (the release workflow does this).
DEB_FLAGS ?=
deb: dist
	rm -rf build/deb && mkdir -p build/deb
	cp dist/$(SRCNAME)-$(VERSION).tar.gz build/deb/amdgpu-exporter_$(VERSION).orig.tar.gz
	tar -xzf dist/$(SRCNAME)-$(VERSION).tar.gz -C build/deb
	cp -r packaging/debian build/deb/$(SRCNAME)-$(VERSION)/debian
	cd build/deb/$(SRCNAME)-$(VERSION) && dpkg-buildpackage -us -uc -b $(DEB_FLAGS)
	@ls -1 build/deb/*.deb

rpm: dist
	rm -rf build/rpm && mkdir -p build/rpm/SOURCES
	cp dist/$(SRCNAME)-$(VERSION).tar.gz build/rpm/SOURCES/
	rpmbuild --define '_topdir $(CURDIR)/build/rpm' -ba packaging/rpm/amdgpu-exporter.spec
	@find build/rpm -name '*.rpm'

# makepkg uses a source file already next to the PKGBUILD instead of
# downloading it, so this builds the AUR package from the local tree.
arch: dist
	rm -rf build/arch && mkdir -p build/arch
	cp packaging/arch/PKGBUILD dist/$(SRCNAME)-$(VERSION).tar.gz build/arch/
	cd build/arch && makepkg -f --skipchecksums
	@ls -1 build/arch/*.pkg.tar.*

clean:
	rm -rf bin build dist
