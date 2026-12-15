# Build on the host platform and cross-compile, so multi-arch images do not run Go under emulation.
FROM --platform=$BUILDPLATFORM golang:1.26.8-alpine@sha256:8ac98ca534ac3f51e1f420a1dd2c15e74c75cfa0f23f3ad27eb5d7236c349a0c AS build
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
ARG COMMIT=unknown
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION} -X main.commit=${COMMIT}" -o /out/consent ./cmd/consent

# The quickstart image adds a shell for the setup script. It is for deploy/compose/quickstart.yml
# only and is never published. The production image is the last stage, so a plain
# `docker build` still produces it.
FROM alpine:3.25.0@sha256:69447917796609cfd4bc55d0e4989e311549510ca3c5ee4eb768e25dce5f78bc AS quickstart
COPY --from=build /out/consent /usr/local/bin/consent
USER 65532:65532
ENTRYPOINT ["consent"]

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
COPY --from=build /out/consent /usr/local/bin/consent
USER 65532:65532
EXPOSE 8080 8081
HEALTHCHECK --interval=30s --timeout=3s --start-period=10s --retries=3 CMD ["consent", "healthcheck"]
ENTRYPOINT ["consent"]
CMD ["serve", "--addr", ":8080", "--metrics-addr", ":8081"]
