# SPDX-FileCopyrightText: 2026 Philip Eklöf
#
# SPDX-License-Identifier: MIT

BUILD_DIR := build

JNI_DIR := android/app/src/main/jniLibs/arm64-v8a
ASSETS_DIR := android/app/src/main/assets

# Everything that the builds need is unpacked in one directory.
DEPS := $(CURDIR)/deps
SYSTEM_PATH := $(PATH)
export PATH := $(DEPS)/go/bin:$(DEPS)/java/bin:$(SYSTEM_PATH)
export JAVA_HOME := $(DEPS)/java
export ANDROID_HOME := $(DEPS)/android
RUN_GRADLE := "$(DEPS)/gradle/bin/gradle" -p android testDebugUnitTest
DEBUG_TASKS := lintDebug assembleDebug
RELEASE_TASKS := lintRelease assembleRelease
export GOMODCACHE := $(DEPS)/gomod
# Go finds its own files, and this could point to those of another version.
unexport GOROOT
# Go would otherwise write files that rm -r can't remove.
export GOFLAGS := -modcacherw
# Go would otherwise download another version of itself when go.mod asks for it.
export GOTOOLCHAIN := local
# What make downloads has saved comes first. Go checks it like any download.
ifneq ($(wildcard downloads/gomod),)
export GOPROXY := file://$(CURDIR)/downloads/gomod,$(if $(GOPROXY),$(GOPROXY),https://proxy.golang.org,direct)
endif

VERSION := $(shell git describe --tags --match='v*' --always --dirty 2>/dev/null)
UNSIGNED_APK := $(BUILD_DIR)/qroc-release-unsigned.apk
SIGNED_APK := $(BUILD_DIR)/qroc-release-signed.apk
# A release is always built on this platform, as the app's tools need it.
TARBALL := $(BUILD_DIR)/qroc-$(VERSION)-linux-amd64.tar.gz

# begin and end tell which target starts or is done, in bold in a terminal.
say = @printf '$(1)$(if $(MAKE_TERMOUT),\033[1m%s\033[0m,%s)\n' '==> $@: $(2)'
begin = $(call say,\n,$(1))
end = $(call say,,$(1))

.PHONY: all release verify-sign verify-reproducible \
	receiver tarball apk-debug apk-release \
	helper helper-android screenshots deps downloads update licences test race vet \
	no-receive test-scripts check clean

# Build the command before even starting the Android downloads.
.NOTPARALLEL: all release
all: receiver apk-debug
release: tarball apk-release

# The emulator and the Go module that draws the GIFs are only needed here.
screenshots: licences
	mkdir -p $(BUILD_DIR)
	scripts/screenshots.py

# The checks use a copy of the phone helper built for this computer.
helper:
	$(call begin,building sender for the checks)
	CGO_ENABLED=0 go build -o $(BUILD_DIR)/ ./cmd/sender
	$(call end,done and in $(BUILD_DIR)/sender)

# The caller's path keeps a cached Go from overriding the system Go.
receiver: PATH := $(SYSTEM_PATH)
receiver:
	$(call begin,building qroc)
	@set -e; \
	compiler=go; \
	if [ "$$USE_SYSTEM_GO" != yes ] && [ "$$(uname -sm)" = "Linux x86_64" ]; then \
		scripts/deps.py --go-only; \
		compiler="$(DEPS)/go/bin/go"; \
	fi; \
	CGO_ENABLED=0 "$$compiler" build -trimpath \
		-ldflags="-s -w -X pxy.se/go/qroc/cmd/qroc/internal/cli.version=$(VERSION:v%=%)" \
		-o $(BUILD_DIR)/ ./cmd/qroc
	$(call end,done and in $(BUILD_DIR)/qroc)

# tarball packs qroc for a release, with its licences and the manual. The same
# build of a commit always gives the same file, as the date is that of the
# commit and gzip doesn't add its own.
tarball: receiver
	$(call begin,packing qroc)
	GOPROXY=off scripts/licences.py qroc > $(BUILD_DIR)/LICENSES.txt
	@set -e; \
	date=$$(git show -s --no-show-signature --format=@%ct HEAD); \
	tar -c -I 'gzip -n' -f "$(TARBALL)" \
		--mtime="$$date" --owner=0 --group=0 --numeric-owner --mode=u=rwX,go=rX \
		--transform='s,^,$(notdir $(TARBALL:.tar.gz=))/,' \
		-C $(BUILD_DIR) qroc LICENSES.txt -C "$(CURDIR)/doc" manual.md
	$(call end,done and in $(TARBALL))

# deps downloads everything that the builds need and that isn't there yet. The
# targets for the app always run it, as a version may have changed.
deps:
	$(call begin,downloading what is missing in deps/)
	scripts/deps.py
	$(call end,done)

# downloads saves the original files for a computer without internet access,
# where make deps checks and unpacks them.
downloads:
	$(call begin,downloading the original files)
	scripts/deps.py --save
	$(call end,done and in downloads/)

# update shows which newer versions there are, or updates what is set in GOLANG,
# JAVA, GRADLE, SDK, GOMOD and ANDROID. doc/updating.md has the details. It
# builds both variants to find the files that they need.
update: deps
	@scripts/update.py $(RUN_GRADLE) $(DEBUG_TASKS) $(RELEASE_TASKS)

# apk-debug builds the app, signed with a debug key. The result is
# build/qroc-debug.apk, a copy of the one that Gradle keeps in its own
# directory.
apk-debug: helper-android licences
	$(call begin,testing and building the app)
	$(RUN_GRADLE) $(DEBUG_TASKS) --offline
	mkdir -p $(BUILD_DIR)
	cp android/app/build/outputs/apk/debug/app-debug.apk \
		$(BUILD_DIR)/qroc-debug.apk
	$(call end,done and in $(BUILD_DIR)/qroc-debug.apk)

# Gradle builds the release APK without a signing key.
apk-release: helper-android licences
	$(call begin,testing and building the app)
	$(RUN_GRADLE) $(RELEASE_TASKS) --offline
	mkdir -p $(BUILD_DIR)
	cp android/app/build/outputs/apk/release/app-release-unsigned.apk \
		"$(UNSIGNED_APK)"
	$(call end,done and in $(UNSIGNED_APK). See doc/releasing.md to sign it.)

# Verification also works for an APK signed on another computer.
verify-sign:
	@scripts/verify.py "$(SIGNED_APK)"

verify-reproducible:
	@scripts/reproducible.py "$(SIGNED_APK)"

# Android unpacks the sender only when it has a native library name.
# Remove old copies to keep Gradle from packaging them in the APK.
#
# The build only uses modules that make deps has downloaded. With GOPROXY=off
# Go would also reuse the version that it has cached for this commit, even if
# the commit has got a tag since then.
helper-android: deps
	$(call begin,building sender for the app)
	GOPROXY="file://$(GOMODCACHE)/cache/download" \
		CGO_ENABLED=0 GOOS=android GOARCH=arm64 go build -trimpath \
		-ldflags="-s -w" -o $(JNI_DIR)/libsender.so ./cmd/sender
	rm -f $(JNI_DIR)/libsend.so $(JNI_DIR)/libcroqr-send.so
	$(call end,done)

# licences collects the notices that have to come with the app.
licences: deps
	$(call begin,collecting the licences)
	mkdir -p $(ASSETS_DIR)
	GOPROXY=off scripts/licences.py sender > $(ASSETS_DIR)/licences.txt
	$(call end,done)

test:
	go test -count=1 ./...

race:
	go test -count=1 -race ./...

vet:
	go vet ./...

# no-receive checks that the linker found no use for croc's receive function.
# It looks for the send function too, to know that the search works.
no-receive: helper
	go tool nm $(BUILD_DIR)/sender | awk ' \
		/croc\.\(\*client\)\.send$$/ { send = 1 } \
		/croc\.\(\*client\)\.receive$$/ { print; receive = 1 } \
		END { exit !send || receive }'

# test-scripts checks downloads, updates and the release targets.
test-scripts:
	PYTHONPATH=scripts python3 -m unittest discover -s scripts/tests -p '*_test.py'

# check runs every check that a commit should pass. Its parts are independent
# of each other and may run in parallel with make -j.
check: vet test race no-receive test-scripts
	@! gofmt -l *.go cmd internal | grep .
	staticcheck ./...
	ruff format -q --check scripts
	ruff check -q scripts
	ty check -q --extra-search-path scripts scripts
	@! awk 'length > 80 && !/http|^[0-9A-F:]+$$/ { print FILENAME ":" FNR }' \
		$$(git ls-files '*.md') | grep .
	reuse lint -q

clean:
	rm -rf $(BUILD_DIR)
