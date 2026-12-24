FROM docker.io/library/golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd cmd
COPY deploy deploy
COPY internal internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /corral-bootc-vdi ./cmd/corral-bootc-vdi

FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build /corral-bootc-vdi /corral-bootc-vdi
USER 65532:65532
ENTRYPOINT ["/corral-bootc-vdi"]
