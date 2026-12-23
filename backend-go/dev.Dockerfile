# Development image for the Go backend: Go toolchain, libvips headers, Poppler's tools, sqlc and qpdf. It starts with the
# budget's layers, character for character, so Docker shares them; qpdf, which only this app needs, comes last.
# Built by scripts/go-dev.sh and by CI, so tests run in the same environment everywhere.
FROM golang:1.27.5-trixie

RUN apt-get update \
    && apt-get install -y --no-install-recommends libvips-dev libheif-plugin-x265 poppler-utils \
    && rm -rf /var/lib/apt/lists/*

# sqlc generates the typed query code (internal/db); pinned to a released version
RUN GOBIN=/usr/local/bin go install github.com/sqlc-dev/sqlc/cmd/sqlc@v1.31.1 \
    && go clean -cache -modcache

# As in the production image: the tests run with the loaders blocked that aren't meant for untrusted files.
# libvips opens a file by what it holds, not by its name: an SVG or a PDF named .jpg would reach librsvg or poppler.
# This refuses every loader that isn't meant for untrusted files (JPEG, PNG, HEIC and the like stay).
ENV VIPS_BLOCK_UNTRUSTED=1

# Cache folder for the named volume scripts/go-dev.sh mounts; writable for whichever user the container runs as
# (a new volume takes over this folder's permissions)
RUN mkdir -m 1777 /go-cache

# qpdf decrypts and merges the dossier's PDFs, as in the production image
RUN apt-get update \
    && apt-get install -y --no-install-recommends qpdf \
    && rm -rf /var/lib/apt/lists/*
