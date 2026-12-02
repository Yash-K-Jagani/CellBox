FROM python:3.12-alpine

RUN apk add --no-cache \
    bash \
    git \
    curl \
    jq \
    ripgrep \
    nodejs \
    npm \
    ca-certificates \
    tzdata

# Create non-root sandbox user and workspace
RUN addgroup -S sandbox && adduser -S sandbox -G sandbox \
    && mkdir -p /workspace /tmp \
    && chown -R sandbox:sandbox /workspace \
    && chmod 1777 /tmp

USER sandbox
WORKDIR /workspace

CMD ["sleep", "infinity"]
