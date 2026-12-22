# The build stage always runs on the builder's own platform and cross-compiles, so no emulation is needed.
FROM --platform=$BUILDPLATFORM golang:1-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
# .git does not get into the image, so whoever builds it passes the version.
ARG VERSION=dev
# Set by BuildKit for each target platform. TARGETVARIANT is v7 for linux/arm/v7, while GOARM takes just 7.
ARG TARGETOS TARGETARCH TARGETVARIANT
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH GOARM=${TARGETVARIANT#v} \
    go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /ductdash ./cmd/ductdash
# An empty directory for the volume: without it a Docker volume would belong to root, and nonroot could not write.
RUN mkdir /data

FROM gcr.io/distroless/static:nonroot
COPY --from=build /ductdash /ductdash
COPY --from=build --chown=nonroot:nonroot /data /data
VOLUME /data
EXPOSE 8080
ENTRYPOINT ["/ductdash", "serve"]
