# Builds Trunkline from source. A release brings its own Dockerfile, docker/Dockerfile,
# which only copies the ready-made program.
FROM --platform=$BUILDPLATFORM node:22-alpine AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY web/ ./
RUN npm run build

FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS program
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY main.go ./
COPY internal/ internal/
COPY web/embed.go web/
COPY --from=web /src/web/dist web/dist
ARG VERSION=dev TARGETOS TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o /trunkline .

FROM alpine:3.25
RUN adduser -S -D -H -u 10001 -G nogroup trunkline && install -d -o trunkline -m 0750 /data
COPY LICENSE /licenses/
COPY --from=program /trunkline /usr/local/bin/trunkline
USER trunkline
VOLUME /data
EXPOSE 8443
ENTRYPOINT ["trunkline"]
CMD ["server", "-http", ":8443", "-self-signed", "-db", "/data/trunkline.db"]
