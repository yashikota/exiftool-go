# Dockerfile for building exiftool.wasm from zeroperl
#
# Usage:
#   docker build -t exiftool-wasm-builder ./build
#   docker run --rm -v $(pwd)/internal/wasmperl/assets:/output exiftool-wasm-builder
#
# Or use the build script:
#   ./build/build.sh

FROM debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0 AS base

ARG TARGETPLATFORM
ARG WASI_SDK_VERSION=27
ARG BINARYEN_VERSION=124

ENV WASI_SDK_VERSION=${WASI_SDK_VERSION} \
    WASI_SDK_PATH=/opt/wasi-sdk

WORKDIR /build

RUN apt-get update && apt-get install -y --no-install-recommends \
    build-essential curl xz-utils zlib1g-dev libbz2-dev ca-certificates \
    clang llvm lld nodejs patch perl python3 git \
    && rm -rf /var/lib/apt/lists/*

RUN ARCH=$(uname -m) && \
    case "${TARGETPLATFORM:-linux/$ARCH}" in \
        linux/arm64*|linux/aarch64*) WASI_ARCH="arm64"; BIN_ARCH="aarch64" ;; \
        *) WASI_ARCH="x86_64"; BIN_ARCH="x86_64" ;; \
    esac && \
    mkdir -p /opt/wasi-sdk /opt/binaryen && \
    curl -fsSL "https://github.com/WebAssembly/wasi-sdk/releases/download/wasi-sdk-${WASI_SDK_VERSION}/wasi-sdk-${WASI_SDK_VERSION}.0-${WASI_ARCH}-linux.tar.gz" \
        | tar -xzf - --strip-components=1 -C /opt/wasi-sdk && \
    curl -fsSL "https://github.com/WebAssembly/binaryen/releases/download/version_${BINARYEN_VERSION}/binaryen-version_${BINARYEN_VERSION}-${BIN_ARCH}-linux.tar.gz" \
        | tar -xzf - --strip-components=1 -C /opt/binaryen && \
    find /opt/wasi-sdk/share/wasi-sysroot/ -name "setjmp.h" -delete

ENV PATH="/opt/binaryen/bin:${PATH}"


FROM base AS zeroperl-src

ARG ZEROPERL_REF=c28db5dd4fc9660e67117dfdb9f18a43623f5f3d

RUN git clone https://github.com/6over3/zeroperl.git /build/repo && \
    cd /build/repo && git checkout "${ZEROPERL_REF}"

COPY patches/ /build/custom-patches/
RUN if [ -d /build/custom-patches ]; then \
        cd /build/repo && \
        for p in /build/custom-patches/*.patch; do \
            [ -f "$p" ] || continue; \
            echo "Applying $p" && patch -p1 < "$p" || exit 1; \
        done; \
    fi


FROM zeroperl-src AS build-libs

RUN chmod +x /build/repo/pipeline/build-wasi-libs.sh && /build/repo/pipeline/build-wasi-libs.sh

RUN mkdir -p /zeroperl && chmod 777 /zeroperl


FROM build-libs AS native-perl

ARG PERL_VERSION=5.42.0
ARG EXIFTOOL_VERSION=13.59
ARG BUILD_EXIFTOOL=true

ENV PERL_VERSION=${PERL_VERSION} \
    EXIFTOOL_VERSION=${EXIFTOOL_VERSION} \
    BUILD_EXIFTOOL=${BUILD_EXIFTOOL} \
    NATIVE_DIR=/build/native \
    REPO_DIR=/build/repo

RUN chmod +x /build/repo/pipeline/*.sh

RUN /build/repo/pipeline/build-native-perl.sh
RUN if [ "${BUILD_EXIFTOOL}" = "true" ]; then /build/repo/pipeline/build-exiftool.sh; fi


FROM native-perl AS wasi-perl

ARG PERL_VERSION=5.42.0
ARG BUILD_EXIFTOOL=true
ARG TRIM=true

ENV PERL_VERSION=${PERL_VERSION} \
    BUILD_EXIFTOOL=${BUILD_EXIFTOOL} \
    TRIM=${TRIM} \
    WASM_DIR=/build/wasm

RUN chmod +x /build/repo/wasi-bin/* && mkdir -p /build/repo/gen

RUN mv /opt/binaryen/bin/wasm-opt /opt/binaryen/bin/wasm-opt-real && \
    cp /build/repo/tools/wasm-opt /opt/binaryen/bin/wasm-opt && \
    chmod +x /opt/binaryen/bin/wasm-opt && \
    /build/repo/pipeline/build-wasi-perl.sh && \
    mv /opt/binaryen/bin/wasm-opt-real /opt/binaryen/bin/wasm-opt

RUN /build/repo/pipeline/prepare-prefix.sh


FROM wasi-perl AS final

ARG STACK_SIZE=8388608
# Storable and the Charset/Lang data push the needed initial memory
# past 32 MiB; the linker reports the exact figure when this is too small.
ARG INITIAL_MEMORY=67108864
ARG ASYNCIFY=true
ARG WASM_OPT_FLAGS=""

ENV STACK_SIZE=${STACK_SIZE} \
    INITIAL_MEMORY=${INITIAL_MEMORY} \
    ASYNCIFY=${ASYNCIFY} \
    WASM_OPT_FLAGS=${WASM_OPT_FLAGS}

RUN /build/repo/pipeline/build-wasm.sh

ARG EXIFTOOL_VERSION=13.59
ARG PERL_VERSION=5.42.0
ARG ZEROPERL_REF=c28db5dd4fc9660e67117dfdb9f18a43623f5f3d
ARG WASI_SDK_VERSION=27
ARG BINARYEN_VERSION=124

# The module, the matching command-line script and a manifest describing
# both are produced together, so they can never get out of sync.
RUN mkdir -p /artifacts && \
    cp /build/wasm/zeroperl.wasm /artifacts/exiftool.wasm && \
    cp "/build/exiftool-${EXIFTOOL_VERSION}/exiftool" /artifacts/exiftool_cli.pl && \
    wasm_sha=$(sha256sum /artifacts/exiftool.wasm | cut -d' ' -f1) && \
    cli_sha=$(sha256sum /artifacts/exiftool_cli.pl | cut -d' ' -f1) && \
    printf '{\n  "exiftool_version": "%s",\n  "perl_version": "%s",\n  "zeroperl_ref": "%s",\n  "wasi_sdk_version": "%s",\n  "binaryen_version": "%s",\n  "wasm_sha256": "%s",\n  "cli_sha256": "%s"\n}\n' \
        "$EXIFTOOL_VERSION" "$PERL_VERSION" "$ZEROPERL_REF" "$WASI_SDK_VERSION" "$BINARYEN_VERSION" "$wasm_sha" "$cli_sha" \
        > /artifacts/manifest.json


FROM debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0
COPY --from=final /artifacts /artifacts
CMD ["sh", "-c", "cp /artifacts/exiftool.wasm /artifacts/exiftool_cli.pl /artifacts/manifest.json /output/"]
