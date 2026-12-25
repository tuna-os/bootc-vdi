# Go builds for the other architectures, so nothing here is emulated.
FROM --platform=$BUILDPLATFORM docker.io/library/golang:1.27 AS build
ARG TARGETOS TARGETARCH VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd cmd
COPY deploy deploy
COPY internal internal
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o /corral-bootc-vdi ./cmd/corral-bootc-vdi

FROM scratch
LABEL org.opencontainers.image.source=https://github.com/tuna-os/bootc-vdi
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build /corral-bootc-vdi /corral-bootc-vdi
USER 65532:65532
ENTRYPOINT ["/corral-bootc-vdi"]
