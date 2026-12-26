FROM cellbox-base:latest

USER root
RUN apk add --no-cache \
    go \
    gcc \
    g++ \
    musl-dev \
    rust \
    cargo \
    openjdk21-jdk \
    ruby \
    php83 \
    perl

USER sandbox
WORKDIR /workspace
CMD ["sleep", "infinity"]
