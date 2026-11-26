FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
ARG GOARCH=arm64
ARG GOARM=
RUN apk add --no-cache ca-certificates
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ cmd/
COPY internal/ internal/
RUN CGO_ENABLED=0 GOOS=linux GOARCH=${GOARCH} GOARM=${GOARM} GOTOOLCHAIN=local \
      go build -trimpath -ldflags="-s -w" -o /out/gnmi-agent ./cmd/gnmi-agent && \
    go version -m /out/gnmi-agent | grep -E 'GOARCH|GOARM'

FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /out/gnmi-agent /gnmi-agent
EXPOSE 9339
ENTRYPOINT ["/gnmi-agent"]
