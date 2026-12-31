FROM golang:1.22-alpine AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -ldflags="-s -w" -o /out/cellbox ./cmd/cellbox

FROM alpine:3.20
RUN apk add --no-cache ca-certificates git python3 nodejs
COPY --from=builder /out/cellbox /usr/local/bin/cellbox
EXPOSE 8080
ENTRYPOINT ["cellbox", "daemon", "--driver", "local", "--addr", "0.0.0.0:8080"]
