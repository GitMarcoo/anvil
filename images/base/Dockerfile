FROM golang:1.26-bookworm

RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates git curl bash coreutils findutils grep sed tar gzip unzip make \
    && rm -rf /var/lib/apt/lists/*

RUN useradd --create-home --uid 10001 --shell /bin/bash anvil \
    && mkdir -p /workspace \
    && chown -R anvil:anvil /workspace

# OpenCode installation method documented by the project. Keep this image free of credentials.
USER anvil
RUN curl -fsSL https://opencode.ai/install | bash

ENV PATH="/home/anvil/.opencode/bin:${PATH}"
WORKDIR /workspace
