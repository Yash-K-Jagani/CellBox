FROM mcr.microsoft.com/playwright:v1.50.0-noble

RUN apt-get update && apt-get install -y --no-install-recommends \
    bash \
    git \
    curl \
    jq \
    python3 \
    && rm -rf /var/lib/apt/lists/*

RUN useradd -m -s /bin/bash sandbox \
    && mkdir -p /workspace /tmp \
    && chown -R sandbox:sandbox /workspace \
    && chmod 1777 /tmp

USER sandbox
WORKDIR /workspace

CMD ["sleep", "infinity"]
