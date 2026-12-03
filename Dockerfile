# Build from source: docker build -t pantau .
# Release images are built by GoReleaser with Dockerfile.goreleaser instead.
FROM golang:1.23-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /pantau ./cmd/pantau
# distroless has no shell, so prepare a data dir owned by the nonroot user here.
# Named volumes inherit this ownership, letting pantau create its database.
RUN mkdir /data && chown 65532:65532 /data

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /pantau /usr/local/bin/pantau
COPY --from=build --chown=65532:65532 /data /data
VOLUME /data
WORKDIR /data
ENV PANTAU_CONFIG=/etc/pantau/pantau.yaml
EXPOSE 8080
ENTRYPOINT ["pantau"]
CMD ["serve", "-log-format", "json"]
