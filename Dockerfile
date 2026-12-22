FROM golang:1-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
# .git в образ не попадает, поэтому версию передаёт тот, кто собирает.
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /ductdash ./cmd/ductdash
# Пустой каталог для тома: без него том Docker достался бы root, и nonroot не смог бы писать.
RUN mkdir /data

FROM gcr.io/distroless/static:nonroot
COPY --from=build /ductdash /ductdash
COPY --from=build --chown=nonroot:nonroot /data /data
VOLUME /data
EXPOSE 8080
ENTRYPOINT ["/ductdash", "serve"]
